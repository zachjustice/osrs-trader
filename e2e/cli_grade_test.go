package e2e

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// `flip grade` scores journaled suggestions against collected 5m data
// (internal/grade). These tests seed market.db directly with SYNTHETIC
// (not fixture-derived) price series, rather than testdata/market's real
// captured data -- the real fixture is naturally gap-y (only buckets with an
// actual trade were captured), which makes it fragile to hit all four
// status outcomes (filled/buy_only/no_fill/no_data) deterministically. A
// hand-built dense series gives byte-exact control over which bucket a
// touch happens in, with no dependency on the wiki at all (grade never
// calls the API), so these run instantly and offline.

const gradeNow = int64(1787273002)

// genGradeRows builds a fully dense 5-minute grid for one item from `start`
// to `end` inclusive, with the same bid/ask/volume on every bucket (or every
// `skipEvery`-th bucket only, for the low-coverage case) -- just enough
// shape for SimulateFlip's touch logic (internal/estimators): bid<=buy_price
// fills a buy, ask>=sell_price fills a sell, both require vol>=1.
func genGradeRows(itemID int, start, end int64, bid, ask int64, skipEvery int) []harness.FiveMinuteRow {
	var rows []harness.FiveMinuteRow
	n := 0
	for ts := start; ts <= end; ts += 300 {
		n++
		if skipEvery > 0 && n%skipEvery != 0 {
			continue
		}
		b, a := bid, ask
		rows = append(rows, harness.FiveMinuteRow{
			TS: ts, ItemID: itemID,
			AvgLowPrice: &b, AvgHighPrice: &a,
			LowPriceVolume: 100, HighPriceVolume: 100,
		})
	}
	return rows
}

type gradedRowJSON struct {
	RecommendationID   int64    `json:"run_id"`
	CreatedAtMs        int64    `json:"created_at_ms"`
	ScoreGeneratedAtMs *int64   `json:"score_generated_at_ms"`
	Item               string   `json:"item"`
	ID                 int      `json:"id"`
	Status             string   `json:"status"`
	RealizedHoldH      *float64 `json:"realized_hold_h"`
	EProfit            float64  `json:"e_profit"`
	TouchImputedProfit float64  `json:"touch_imputed_profit"`
	Coverage           float64  `json:"coverage"`
}

type calibrationJSON struct {
	Semantics          int     `json:"semantics"`
	TierMinutes        int     `json:"tier_minutes"`
	Scored             int     `json:"scored"`
	NoData             int     `json:"no_data"`
	ProfitTouchImputed float64 `json:"profit_touch_imputed"`
}

type gradeJSONOut struct {
	TouchDiagnosticVersion int               `json:"touch_diagnostic_version"`
	Rows                   []gradedRowJSON   `json:"rows"`
	Calibration            []calibrationJSON `json:"calibration"`
	Pending                int               `json:"pending"`
}

// TestGradeEmptyJournal: a fresh journal.db with no Recommendations at all must report
// "No journaled suggestions found" in text mode and exit 0 -- "nothing to
// grade yet" is not an error. --json must still emit a complete, valid
// object ({"rows":[],"calibration":[],"pending":0}), not skip output, so a
// scripted caller never has to special-case an empty journal by parse
// failure.
func TestGradeEmptyJournal(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})

	res := w.MustRun(t, "", float64(gradeNow), "grade")
	if got := res.Stdout; !contains(got, "No journaled suggestions found") {
		t.Errorf("expected the empty-journal message, got:\n%s", got)
	}

	resJSON := w.MustRun(t, "", float64(gradeNow), "grade", "--json")
	var out gradeJSONOut
	if err := json.Unmarshal([]byte(resJSON.Stdout), &out); err != nil {
		t.Fatalf("--json on an empty journal must still be valid JSON: %v\nstdout: %s", err, resJSON.Stdout)
	}
	if len(out.Rows) != 0 || len(out.Calibration) != 0 || out.Pending != 0 {
		t.Errorf("expected an all-empty object, got %+v", out)
	}
}

// TestGradeHelpCallsSavedRowsRecommendations keeps the CLI's operator-facing
// terminology aligned with the journal model while preserving its machine
// output's legacy run_id field.
func TestGradeHelpCallsSavedRowsRecommendations(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	res := w.RunRaw(t, "", 0, "grade", "--help")
	if res.ExitCode != 0 {
		t.Fatalf("grade --help: exit=%d stderr=%s", res.ExitCode, res.Stderr)
	}
	if !contains(res.Stdout, "Only grade Recommendations from the last N hours") {
		t.Errorf("grade --help must describe saved rows as Recommendations, got:\n%s", res.Stdout)
	}
}

// TestGradeStatuses seeds one suggestion per outcome the grader recognizes
// and asserts each lands in the right bucket:
//   - filled:   buy touches early in the buy window, sell touches early in
//     the sell window (dense coverage throughout).
//   - buy_only: buy touches, sell price is never reached in the whole sell
//     window -- graded status "buy_only", `touch_imputed_profit` marks the
//     leftover position to the last observed raw bid (post-tax, via the
//     REAL internal/taxes per internal/grade's `postTaxExit`).
//   - no_fill:  bid never reaches the buy price at all -- "no_fill",
//     touch_imputed_profit 0.
//   - no_data:  buy/sell touch normally, but only 1-in-3 buckets are
//     present (coverage ~0.33) -- GradeAll's MinCoverage=0.5 downgrade
//     forces status "no_data" regardless of what SimulateFlip found,
//     since a suggestion can't be honestly graded on that many holes.
//
// All four suggestions share the same Recommendation, created 41h before FLIP_NOW so
// created_at + horizon(4h) + sell_window(36h) = 40h has already fully elapsed
// (grade_all's `_ready_ts` gate) -- see TestGradePending for the inverse.
func TestGradeStatuses(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})

	const horizonH, sellWindowH = 4.0, 36.0
	horizonS := int64(horizonH * 3600)
	sellWinS := int64(sellWindowH * 3600)
	runTS := gradeNow - 41*3600 // > horizon+sell_window(40h) ago -> ready
	// The Recommendation's identity is opaque and deliberately unrelated to its time:
	// grading reads created_at_ms, never the id.
	const runID = 7

	const buyPrice, sellPrice = int64(100), int64(110)

	// filled: bid touches <=100 and ask touches >=110 throughout -- fills
	// immediately in both windows.
	w.SeedMarket(t, genGradeRows(999, runTS, runTS+horizonS+sellWinS, 95, 115, 0))
	// buy_only: bid touches <=100, but ask stays at 50 the whole time (never
	// >=110) -- buy fills, sell never does.
	w.SeedMarket(t, genGradeRows(998, runTS, runTS+horizonS+sellWinS, 90, 50, 0))
	// no_fill: bid stays at 1000 the whole time (never <=100) -- buy never
	// touches.
	w.SeedMarket(t, genGradeRows(997, runTS, runTS+horizonS+sellWinS, 1000, 1000, 0))
	// no_data: same prices as "filled" but only every 3rd bucket present
	// (~33% coverage), below grade_all's min_coverage=0.5 floor.
	w.SeedMarket(t, genGradeRows(996, runTS, runTS+horizonS+sellWinS, 95, 115, 3))

	// A non-null score_generated_at_ms, deliberately distinct from both
	// run_id and created_at_ms, so the JSON round trip below can only pass
	// by reading the Recommendation's own column, never one of the other two.
	scoreGeneratedAtMs := runTS*1000 - 5000
	w.SeedRecommendations(t, []harness.Recommendation{
		{RecommendationID: runID, CreatedAtMs: runTS * 1000, ScoreGeneratedAtMs: &scoreGeneratedAtMs, GitSHA: "deadbeef", Semantics: 6,
			ConfigJSON: map[string]any{"available_gold": 50000000}},
	})
	mkSug := func(itemID int, name string) harness.Suggestion {
		sw := sellWindowH
		return harness.Suggestion{
			RecommendationID: runID, ItemID: itemID, Name: name,
			BuyPrice: buyPrice, SellPrice: sellPrice, Qty: 10,
			NetUnit: 8, EProfit: 80, PBuy: 0.9, PSell: 0.9,
			Q: 0.1, HorizonHours: horizonH, SellWindowHours: &sw,
		}
	}
	w.SeedSuggestions(t, []harness.Suggestion{
		mkSug(999, "Filled item"),
		mkSug(998, "BuyOnly item"),
		mkSug(997, "NoFill item"),
		mkSug(996, "NoData item"),
	})

	res := w.MustRun(t, "", float64(gradeNow), "grade", "--json")
	var out gradeJSONOut
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("parse grade --json: %v\nstdout: %s", err, res.Stdout)
	}
	if len(out.Rows) != 4 {
		t.Fatalf("expected 4 graded rows, got %d: %+v", len(out.Rows), out.Rows)
	}
	byID := map[int]gradedRowJSON{}
	for _, r := range out.Rows {
		byID[r.ID] = r
	}

	for _, id := range []int{999, 998, 997, 996} {
		r, ok := byID[id]
		if !ok {
			continue
		}
		if r.RecommendationID != runID {
			t.Errorf("item %d: run_id = %d, want %d", id, r.RecommendationID, runID)
		}
		if r.CreatedAtMs != runTS*1000 {
			t.Errorf("item %d: created_at_ms = %d, want %d", id, r.CreatedAtMs, runTS*1000)
		}
		if r.ScoreGeneratedAtMs == nil || *r.ScoreGeneratedAtMs != scoreGeneratedAtMs {
			t.Errorf("item %d: score_generated_at_ms = %v, want %d (its own Recommendation column, distinct from run_id and created_at_ms)",
				id, r.ScoreGeneratedAtMs, scoreGeneratedAtMs)
		}
	}

	if r, ok := byID[999]; !ok || r.Status != "filled" {
		t.Errorf("item 999: expected status=filled, got %+v", r)
	} else {
		// touch_imputed_profit for "filled" is sug.net_unit * sug.qty =
		// 8*10 = 80, taken verbatim from the journaled row: a touch credits
		// the whole quantity at the quoted prices.
		if r.TouchImputedProfit != 80 {
			t.Errorf("item 999 (filled): expected touch_imputed_profit=80 (net_unit*qty), got %v", r.TouchImputedProfit)
		}
		if r.RealizedHoldH == nil {
			t.Errorf("item 999 (filled): expected a non-null realized_hold_h (a completed round trip)")
		}
	}

	if r, ok := byID[998]; !ok || r.Status != "buy_only" {
		t.Errorf("item 998: expected status=buy_only, got %+v", r)
	} else if r.TouchImputedProfit >= 0 {
		// Marked to the last observed bid (90) minus tax minus the 100 buy
		// price -> negative per unit -- the position is underwater, which is
		// exactly why it's flagged buy_only rather than counted as a win.
		t.Errorf("item 998 (buy_only): expected a negative mark (exit bid 90 < buy 100), got %v", r.TouchImputedProfit)
	}

	if r, ok := byID[997]; !ok || r.Status != "no_fill" {
		t.Errorf("item 997: expected status=no_fill, got %+v", r)
	} else if r.TouchImputedProfit != 0 {
		t.Errorf("item 997 (no_fill): expected touch_imputed_profit=0, got %v", r.TouchImputedProfit)
	}

	if r, ok := byID[996]; !ok || r.Status != "no_data" {
		t.Errorf("item 996: expected status=no_data (coverage below the 0.5 floor), got %+v", r)
	}

	// Calibration is stratified by recommendations.semantics (internal/grade's
	// CalibrationBySemantics) -- everything here is semantics=6, so there
	// must be exactly one calibration bucket, scoring the 3 non-no_data rows
	// (filled + buy_only + no_fill) and excluding the no_data one.
	if len(out.Calibration) != 1 {
		t.Fatalf("expected exactly one calibration stratum (all rows share semantics=6), got %d: %+v",
			len(out.Calibration), out.Calibration)
	}
	cal := out.Calibration[0]
	if cal.Semantics != 6 {
		t.Errorf("calibration.semantics: got %d, want 6", cal.Semantics)
	}
	if cal.Scored != 3 {
		t.Errorf("calibration.scored: got %d, want 3 (no_data rows are excluded from scoring)", cal.Scored)
	}
	if cal.NoData != 1 {
		t.Errorf("calibration.no_data: got %d, want 1", cal.NoData)
	}
}

// TestGradePending: a suggestion whose Recommendation + horizon + sell_window has
// NOT yet elapsed must be reported as pending, never graded on a
// still-open window (grade_all's `_ready_ts` gate) -- even though it has
// full 5m coverage seeded, exactly like the "filled" case above, so a
// no_data misclassification here would prove the pending gate itself is
// broken, not a coverage problem.
func TestGradePending(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})

	runTS := gradeNow - 1*3600 // only 1h elapsed; horizon+sell_window = 40h
	const runID = 11
	horizonS := int64(4 * 3600)
	sellWinS := int64(36 * 3600)
	w.SeedMarket(t, genGradeRows(995, runTS, runTS+horizonS+sellWinS, 95, 115, 0))
	w.SeedRecommendations(t, []harness.Recommendation{{RecommendationID: runID, CreatedAtMs: runTS * 1000, GitSHA: "abc", Semantics: 6, ConfigJSON: map[string]any{}}})
	sw := 36.0
	w.SeedSuggestions(t, []harness.Suggestion{{
		RecommendationID: runID, ItemID: 995, Name: "Pending item",
		BuyPrice: 100, SellPrice: 110, Qty: 10, NetUnit: 8, EProfit: 80,
		PBuy: 0.9, PSell: 0.9, Q: 0.1, HorizonHours: 4, SellWindowHours: &sw,
	}})

	res := w.MustRun(t, "", float64(gradeNow), "grade", "--json")
	var out gradeJSONOut
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("parse grade --json: %v\nstdout: %s", err, res.Stdout)
	}
	if len(out.Rows) != 0 {
		t.Errorf("expected 0 graded rows (suggestion still inside its horizon+sell_window), got %d: %+v", len(out.Rows), out.Rows)
	}
	if out.Pending != 1 {
		t.Errorf("expected pending=1, got %d", out.Pending)
	}
}

// TestGradeCalibrationStratifiedBySemantics: two Recommendations journaled
// under DIFFERENT `recommendations.semantics` values must never be blended into
// one calibration summary: calibration slices by recommendations.semantics. We
// seed one filled suggestion under semantics=6 and one under a fake older
// semantics=3, and assert the JSON carries two separate calibration entries,
// each scoring exactly its own row.
func TestGradeCalibrationStratifiedBySemantics(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})

	horizonS := int64(4 * 3600)
	sellWinS := int64(36 * 3600)
	runATS := gradeNow - 41*3600
	runBTS := gradeNow - 42*3600 // also ready, and a second run of its own
	const runA, runB = 21, 22

	w.SeedMarket(t, genGradeRows(991, runATS, runATS+horizonS+sellWinS, 95, 115, 0))
	w.SeedMarket(t, genGradeRows(992, runBTS, runBTS+horizonS+sellWinS, 95, 115, 0))

	w.SeedRecommendations(t, []harness.Recommendation{
		{RecommendationID: runA, CreatedAtMs: runATS * 1000, GitSHA: "a", Semantics: 6, ConfigJSON: map[string]any{}},
		{RecommendationID: runB, CreatedAtMs: runBTS * 1000, GitSHA: "b", Semantics: 3, ConfigJSON: map[string]any{}},
	})
	sw := 36.0
	w.SeedSuggestions(t, []harness.Suggestion{
		{RecommendationID: runA, ItemID: 991, Name: "SemSix", BuyPrice: 100, SellPrice: 110, Qty: 10,
			NetUnit: 8, EProfit: 80, PBuy: 0.9, PSell: 0.9, Q: 0.1, HorizonHours: 4, SellWindowHours: &sw},
		{RecommendationID: runB, ItemID: 992, Name: "SemThree", BuyPrice: 100, SellPrice: 110, Qty: 10,
			NetUnit: 8, EProfit: 80, PBuy: 0.9, PSell: 0.9, Q: 0.1, HorizonHours: 4, SellWindowHours: &sw},
	})

	res := w.MustRun(t, "", float64(gradeNow), "grade", "--json")
	var out gradeJSONOut
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("parse grade --json: %v\nstdout: %s", err, res.Stdout)
	}
	if len(out.Calibration) != 2 {
		t.Fatalf("expected 2 calibration strata (semantics 3 and 6 never blended), got %d: %+v",
			len(out.Calibration), out.Calibration)
	}
	for _, cal := range out.Calibration {
		if cal.Scored != 1 {
			t.Errorf("semantics %d: expected exactly 1 scored suggestion in its own stratum, got %d", cal.Semantics, cal.Scored)
		}
	}
}

// TestGradeCSVHeader: the --csv writer's 28 columns, exact names and order
// (cmd/flip/grade.go's `writeGradeCSV`) -- this is the machine contract
// external tooling (and this e2e suite's own future consumers) can
// rely on staying stable across the Go rewrite.
func TestGradeCSVHeader(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})

	runTS := gradeNow - 41*3600
	const runID = 31
	horizonS := int64(4 * 3600)
	sellWinS := int64(36 * 3600)
	w.SeedMarket(t, genGradeRows(993, runTS, runTS+horizonS+sellWinS, 95, 115, 0))
	scoreGeneratedAtMs := runTS*1000 - 5000
	w.SeedRecommendations(t, []harness.Recommendation{{RecommendationID: runID, CreatedAtMs: runTS * 1000, ScoreGeneratedAtMs: &scoreGeneratedAtMs, GitSHA: "a", Semantics: 6, ConfigJSON: map[string]any{}}})
	sw := 36.0
	w.SeedSuggestions(t, []harness.Suggestion{{
		RecommendationID: runID, ItemID: 993, Name: "CSV item", BuyPrice: 100, SellPrice: 110, Qty: 10,
		NetUnit: 8, EProfit: 80, PBuy: 0.9, PSell: 0.9, Q: 0.1, HorizonHours: 4, SellWindowHours: &sw,
	}})

	csvPath := w.Path("grades.csv")
	w.MustRun(t, "", float64(gradeNow), "grade", "--csv", csvPath)
	b, err := readFile(csvPath)
	if err != nil {
		t.Fatalf("read grades.csv: %v", err)
	}
	header := harness.CSVHeader(t, string(b))
	want := []string{"run_id", "created_at_ms", "item", "id", "buy", "sell", "qty", "status",
		"p_buy", "p_sell", "p_buy_lcb", "p_sell_lcb",
		"ess_buy", "ess_sell", "sell_window_hours", "expected_hold_h",
		// touch_imputed_profit is the touch diagnostic, renamed in place
		// from realized_profit, which it never was.
		"realized_hold_h", "e_profit", "touch_imputed_profit", "coverage",
		// Appended by schema v4, at the END on purpose: every column above
		// keeps the index a consumer already reads it from.
		"expected_buy_wait_h", "realized_buy_wait_h",
		// The tier a row was scored under. Rows from different tiers are
		// different measurements; without this column a consumer cannot
		// separate them and will silently pool them.
		"tier_minutes",
		// The Recommendation's separate, nullable score-generation time -- distinct
		// from both run_id (opaque identity) and created_at_ms (the Recommendation's
		// event time).
		"score_generated_at_ms",
		// The Recommendation's semantics, the scores' age at the request
		// (created_at_ms - score_generated_at_ms) and whether the row only
		// repeats an earlier poll's Market Snapshot exposure.
		"semantics", "score_age_ms", "polling_copy",
		// The touch diagnostic's contract version.
		"touch_diagnostic_version"}
	if len(header) != 28 {
		t.Fatalf("expected 28 columns, got %d: %v", len(header), header)
	}
	for i, col := range want {
		if header[i] != col {
			t.Errorf("column %d: got %q, want %q (full header: %v)", i, header[i], col, header)
		}
	}

	// The column has to carry the tier, not just exist: horizon_hours = 4
	// is a 480-minute round-trip deadline (a tier splits 50/50, so the tier
	// is the buy window * 120).
	rows := harness.ParseCSV(t, string(b))
	if len(rows) != 1 {
		t.Fatalf("expected 1 CSV data row, got %d", len(rows))
	}
	if got := rows[0]["tier_minutes"]; got != "480" {
		t.Errorf("tier_minutes: got %q, want \"480\" (horizon_hours=4 -> a 480m tier)", got)
	}
	if want := strconv.FormatInt(scoreGeneratedAtMs, 10); rows[0]["score_generated_at_ms"] != want {
		t.Errorf("score_generated_at_ms: got %q, want %q (the Recommendation's own column, not run_id or created_at_ms)",
			rows[0]["score_generated_at_ms"], want)
	}
	if rows[0]["semantics"] != "6" || rows[0]["score_age_ms"] != "5000" || rows[0]["polling_copy"] != "false" {
		t.Errorf("semantics/score_age_ms/polling_copy = %q/%q/%q, want 6/5000/false",
			rows[0]["semantics"], rows[0]["score_age_ms"], rows[0]["polling_copy"])
	}
	if rows[0]["touch_imputed_profit"] != "80" || rows[0]["touch_diagnostic_version"] != "1" {
		t.Errorf("touch_imputed_profit/touch_diagnostic_version = %q/%q, want 80/1",
			rows[0]["touch_imputed_profit"], rows[0]["touch_diagnostic_version"])
	}
}

// TestGradeNamesItsProfitATouchDiagnostic pins that grade's touch-imputed
// profit is called that, with its contract version, in the report and in
// --json, and that no profit in either is called realized. The CSV's names
// are pinned by TestGradeCSVHeader.
func TestGradeNamesItsProfitATouchDiagnostic(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})

	runTS := gradeNow - 41*3600
	const runID = 41
	horizonS := int64(4 * 3600)
	sellWinS := int64(36 * 3600)
	w.SeedMarket(t, genGradeRows(989, runTS, runTS+horizonS+sellWinS, 95, 115, 0))
	w.SeedRecommendations(t, []harness.Recommendation{{RecommendationID: runID, CreatedAtMs: runTS * 1000, GitSHA: "a", Semantics: 6, ConfigJSON: map[string]any{}}})
	sw := 36.0
	w.SeedSuggestions(t, []harness.Suggestion{{
		RecommendationID: runID, ItemID: 989, Name: "Touch item", BuyPrice: 100, SellPrice: 110, Qty: 10,
		NetUnit: 8, EProfit: 80, PBuy: 0.9, PSell: 0.9, Q: 0.1, HorizonHours: 4, SellWindowHours: &sw,
	}})

	res := w.MustRun(t, "", float64(gradeNow), "grade", "--json")
	var out gradeJSONOut
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("parse grade --json: %v\nstdout: %s", err, res.Stdout)
	}
	if out.TouchDiagnosticVersion != 1 {
		t.Errorf("touch_diagnostic_version = %d, want 1", out.TouchDiagnosticVersion)
	}
	if len(out.Rows) != 1 || out.Rows[0].TouchImputedProfit != 80 {
		t.Errorf("rows = %+v, want one row with touch_imputed_profit 80", out.Rows)
	}
	if len(out.Calibration) != 1 || out.Calibration[0].ProfitTouchImputed != 80 {
		t.Errorf("calibration = %+v, want one stratum with profit_touch_imputed 80", out.Calibration)
	}
	for _, old := range []string{`"realized_profit"`, `"profit_realized"`} {
		if contains(res.Stdout, old) {
			t.Errorf("--json still names a touch-imputed profit %s:\n%s", old, res.Stdout)
		}
	}

	report := w.MustRun(t, "", float64(gradeNow), "grade").Stdout
	for _, want := range []string{"Touch diagnostic v1:", "It is not realized profit", "touch-imputed 80 (touch diagnostic v1;"} {
		if !contains(report, want) {
			t.Errorf("report lacks %q:\n%s", want, report)
		}
	}
	if contains(report, "realized 80") {
		t.Errorf("report still calls the touch-imputed profit realized:\n%s", report)
	}
}

// -- explicit owner validation and cross-account isolation -----------------

// TestGradeRequiresAnExplicitAccount pins the three ways of getting --user
// wrong for `grade`, mirroring TestRunRequiresAnExplicitAccount
// (cli_run_owner_test.go): omitted, malformed, and naming an account that
// does not exist all fail with a distinct message, before grading reads any
// personal row.
func TestGradeRequiresAnExplicitAccount(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args []string
		want string
	}{
		{name: "omitted", args: []string{"grade"}, want: "--user is required"},
		{name: "malformed", args: []string{"grade", "--user", "not-an-account"}, want: "is not an account id"},
		{name: "nonexistent", args: []string{"grade", "--user", "11111111-2222-4333-8444-555555555555"}, want: "no account"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := harness.NewWorkdir(t)
			w.WriteConfig(t, harness.Config{})
			w.SeedDefaultOwner(t) // a real account exists; none of these name it

			// RunRaw: the ordinary Run/MustRun helper supplies the very
			// flag these cases are about (withDefaultOwner).
			res := w.RunRaw(t, "", float64(gradeNow), tc.args...)
			if res.ExitCode == 0 {
				t.Fatalf("expected a nonzero exit, got 0\nstdout:\n%s", res.Stdout)
			}
			if !contains(res.Stderr, tc.want) {
				t.Errorf("stderr = %q, want it to contain %q", res.Stderr, tc.want)
			}
			if !contains(res.Stderr, "flip accounts list") {
				t.Errorf("stderr = %q, want it to point at `flip accounts list`", res.Stderr)
			}
			if res.Stdout != "" {
				t.Errorf("stdout = %q, want nothing printed before an owner is validated", res.Stdout)
			}
		})
	}
}

// TestGradeIsolatesOverlappingItemIDsAcrossAccounts proves that grading one
// Account never reads another Account's suggestions, even when both
// journaled a recommendation for the exact same item at the exact same
// moment. The legacy run_id field itself cannot collide across Accounts (an AUTOINCREMENT
// primary key over the whole table), so the identifier that can genuinely
// coincide -- and the one an analysis service must not blend on -- is the
// item id.
func TestGradeIsolatesOverlappingItemIDsAcrossAccounts(t *testing.T) {
	t.Parallel()
	const otherAccount = "33333333-3333-4333-8333-333333333333"
	const itemID = 977

	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})

	runTS := gradeNow - 41*3600
	horizonS := int64(4 * 3600)
	sellWinS := int64(36 * 3600)
	// Dense coverage that fills both legs for every price used below, so a
	// difference in the graded outcome can only come from which account's
	// suggestion for item 977 actually got read.
	w.SeedMarket(t, genGradeRows(itemID, runTS, runTS+horizonS+sellWinS, 95, 115, 0))

	w.SeedRecommendations(t, []harness.Recommendation{
		{RecommendationID: 601, CreatedAtMs: runTS * 1000, GitSHA: "ours", Semantics: 6, ConfigJSON: map[string]any{}},
		{Owner: otherAccount, RecommendationID: 602, CreatedAtMs: runTS * 1000, GitSHA: "theirs", Semantics: 6, ConfigJSON: map[string]any{}},
	})
	sw := 36.0
	w.SeedSuggestions(t, []harness.Suggestion{
		{
			RecommendationID: 601, ItemID: itemID, Name: "Ours", BuyPrice: 100, SellPrice: 110, Qty: 10,
			NetUnit: 8, EProfit: 80, PBuy: 0.9, PSell: 0.9, Q: 0.1, HorizonHours: 4, SellWindowHours: &sw,
		},
		// The other Account's row for the SAME item, at the SAME moment,
		// with numbers deliberately different enough (qty, net_unit) that
		// any blending would show up in touch_imputed_profit below.
		{
			Owner: otherAccount, RecommendationID: 602, ItemID: itemID, Name: "Theirs", BuyPrice: 100, SellPrice: 110, Qty: 999,
			NetUnit: 800, EProfit: 8000, PBuy: 0.9, PSell: 0.9, Q: 0.1, HorizonHours: 4, SellWindowHours: &sw,
		},
	})

	res := w.MustRun(t, "", float64(gradeNow), "grade", "--json")
	var out gradeJSONOut
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("parse grade --json: %v\nstdout: %s", err, res.Stdout)
	}
	if len(out.Rows) != 1 {
		t.Fatalf("graded %d rows for item %d shared by two Accounts, want exactly 1 (our own): %+v", len(out.Rows), itemID, out.Rows)
	}
	if out.Rows[0].TouchImputedProfit != 80 {
		t.Errorf("touch_imputed_profit = %v, want 80 (our own net_unit(8)*qty(10)); got the other Account's numbers instead", out.Rows[0].TouchImputedProfit)
	}
}

// -- journal.db integrity: schema-version downgrade guard + FK enforcement --
//
// This e2e suite is now the only coverage for either invariant
// (schema-version downgrade guard / foreign-key enforcement), and it
// exercises them against a hand-seeded DB, never through the real `flip`
// binary or against a black-box invariant. journal.db is the
// irreplaceable operator record (docs/architecture.md, "Two databases")
// -- a port that silently misreads a newer journal.db, or silently accepts
// an orphan suggestion under a nonexistent Recommendation id, corrupts that record
// without any visible symptom until `flip grade`/`/tune` quietly builds on
// bad data.

// TestGradeJournalTooNewFails: internal/journal's SchemaVersion guard
// (`PRAGMA user_version` on the DB file) must refuse to open a journal.db
// stamped with a HIGHER user_version than the running code understands --
// an old binary opening a database written by a newer one (a downgrade) --
// rather than silently reading a partial/mismatched view. We hand-stamp
// user_version=999 directly (no code path in this suite can otherwise
// produce a "newer" journal.db) and confirm `flip grade` (any command that
// opens Journal) fails loudly: nonzero exit, and a message that names the
// mismatch, not a silent "no suggestions found" success.
func TestGradeJournalTooNewFails(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})

	db := harness.OpenJournalDB(t, w.JournalPath()) // creates schema, sets user_version=SchemaVersion
	harness.SeedUsersRows(t, db, []harness.User{{
		UserID: harness.DefaultOwnerID, Email: "owner@example.com", DisplayName: "Owner",
		Status: "active", Role: "user", CreatedAtMs: 1, UpdatedAtMs: 1,
	}})
	if _, err := db.Exec("PRAGMA user_version = 999"); err != nil {
		t.Fatalf("stamp user_version=999: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close journal.db: %v", err)
	}

	// RunRaw, not Run: the ordinary helper seeds the default account, which
	// means opening this deliberately unopenable journal.
	res := w.RunRaw(t, "", float64(gradeNow), "grade", "--user", harness.DefaultOwnerID)
	if res.ExitCode == 0 {
		t.Fatalf("expected a nonzero exit when journal.db's user_version(999) exceeds SchemaVersion, got 0\nstdout:%s\nstderr:%s",
			res.Stdout, res.Stderr)
	}
	if !contains(res.Stdout, "No journaled suggestions found") && !contains(res.Stderr, "999") {
		// Not asserting the exact exception class/text (that's an
		// implementation detail a Go port will phrase differently), but the
		// failure must be loud and must reference the actual mismatched
		// version somewhere, not silently present as an empty journal.
		t.Errorf("expected the failure to surface the version mismatch (e.g. mention 999 or SCHEMA_VERSION), got:\nstdout:%s\nstderr:%s",
			res.Stdout, res.Stderr)
	}
}

// TestGradeCurrentJournalOpensWithoutBackupOrNotice pins the upgrade-on-open
// no-op at the process level: a journal already at the current version is
// opened by the real binary with nothing written beside it and nothing added
// to stderr. (The upgrade itself is TestOlderJournalIsUpgradedOnOpenWithBackupAndStderrNotice;
// TestGradeJournalTooOldFails pins that an old journal with no step path is
// still refused.)
func TestGradeCurrentJournalOpensWithoutBackupOrNotice(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	db := harness.OpenJournalDB(t, w.JournalPath())
	harness.SeedUsersRows(t, db, []harness.User{{
		UserID: harness.DefaultOwnerID, Email: "owner@example.com", DisplayName: "Owner",
		Status: "active", Role: "user", CreatedAtMs: 1, UpdatedAtMs: 1,
	}})
	harness.SeedCharacterRows(t, db, harness.DefaultOwnerID)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	res := w.RunRaw(t, "", float64(gradeNow), "grade", "--user", harness.DefaultOwnerID)
	if res.ExitCode != 0 {
		t.Fatalf("grade on a current journal failed: exit=%d stdout=%s stderr=%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if contains(res.Stderr, "upgraded") {
		t.Errorf("a current journal printed an upgrade notice: %s", res.Stderr)
	}
	backups, err := filepath.Glob(w.JournalPath() + ".v*-pre-v*")
	if err != nil || len(backups) != 0 {
		t.Errorf("backups beside a current journal = %v (%v), want none", backups, err)
	}
}

// The --user validation open must carry the resolved template: it is the
// first journal opener when grade runs against an older operator journal.
func TestGradeUpgradesV14WithConfiguredPreferences(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	members := false
	minProfit := int64(7654)
	w.WriteConfig(t, harness.Config{Members: &members, MinProfitPerSlot: &minProfit, BlacklistIDs: []int{4151}})
	db := harness.OpenJournalDBAtVersion(t, w.JournalPath(), 14)
	harness.SeedUsersRows(t, db, []harness.User{{
		UserID: harness.DefaultOwnerID, Email: "owner@example.com", DisplayName: "Owner",
		Status: "active", Role: "user", CreatedAtMs: 1, UpdatedAtMs: 1,
	}})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	res := w.RunRaw(t, "", float64(gradeNow), "grade", "--user", harness.DefaultOwnerID)
	if res.ExitCode == 0 || !contains(res.Stderr, "no Characters yet") {
		t.Fatalf("grade after an empty legacy upgrade = %+v, want a Character selection refusal", res)
	}
	got := harness.OpenJournalDBAsIs(t, w.JournalPath())
	var profit int64
	var blacklist string
	if err := got.QueryRow(`SELECT min_profit_per_slot, blacklist_ids_json FROM user_preferences WHERE user_id = ?`, harness.DefaultOwnerID).Scan(&profit, &blacklist); err != nil {
		t.Fatal(err)
	}
	if profit != minProfit || blacklist != `[4151]` {
		t.Fatalf("migrated preferences: min_profit_per_slot=%d blacklist_ids=%s, want %d and [4151]", profit, blacklist, minProfit)
	}
}

// TestOlderJournalIsUpgradedOnOpenWithBackupAndStderrNotice drives the real
// binary against a v13 journal: it must write a checked backup beside it,
// upgrade it to the current schema, say so on stderr only, keep (and backfill)
// its rows, and give every existing Account exactly one version-1 Personal
// preferences row copied from the operator's configuration. Opening it again
// changes nothing.
func TestOlderJournalIsUpgradedOnOpenWithBackupAndStderrNotice(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	members := false
	minProfit := int64(4321)
	w.WriteConfig(t, harness.Config{Members: &members, MinProfitPerSlot: &minProfit, BlacklistIDs: []int{13190}})
	db := harness.OpenJournalDBAtVersion(t, w.JournalPath(), 13)
	for _, stmt := range []string{
		`INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
			VALUES ('` + harness.DefaultOwnerID + `', 'owner@example.com', 'owner@example.com', 'Owner', 'active', 'user', 1, 1)`,
		`INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
			VALUES ('f0000000-0000-4000-8000-000000000002', 'second@example.com', 'second@example.com', 'Second', 'pending', 'user', 1, 1)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed v13 journal: %v", err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	res := w.RunRaw(t, "", float64(gradeNow), "accounts", "list")
	if res.ExitCode != 0 {
		t.Fatalf("opening a v13 journal failed: exit=%d stdout=%s stderr=%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	current := harness.OpenJournalDB(t, filepath.Join(t.TempDir(), "current.db"))
	wantVersion := userVersion(t, current)
	current.Close()
	backups, err := filepath.Glob(fmt.Sprintf("%s.v13-pre-v%d-*", w.JournalPath(), wantVersion))
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups = %v (%v), want exactly one named journal.db.v13-pre-v%d-<timestamp>", backups, err, wantVersion)
	}
	if !contains(res.Stderr, fmt.Sprintf("from schema version 13 to %d", wantVersion)) || !contains(res.Stderr, filepath.Base(backups[0])) {
		t.Errorf("stderr does not report the upgrade and its backup %s:\n%s", backups[0], res.Stderr)
	}
	if contains(res.Stdout, "upgraded") {
		t.Errorf("the upgrade notice leaked onto stdout:\n%s", res.Stdout)
	}

	got := harness.OpenJournalDBAsIs(t, w.JournalPath())
	var version int
	if err := got.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != wantVersion {
		t.Errorf("user_version = %d (%v), want %d", version, err, wantVersion)
	}
	var characters int
	if err := got.QueryRow(`SELECT count(*) FROM characters`).Scan(&characters); err != nil || characters != 0 {
		t.Errorf("unpopulated upgrade linked %d Characters (%v)", characters, err)
	}
	assertUpgradedPreferences := func(when string) {
		t.Helper()
		rows, err := got.Query(`SELECT u.user_id, p.version, p.members, p.min_profit_per_slot, p.blacklist_ids_json, p.display_json, p.notifications_json
			FROM users u LEFT JOIN user_preferences p ON p.user_id = u.user_id ORDER BY u.user_id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		n := 0
		for rows.Next() {
			n++
			var id string
			var version, members, minProfit sql.NullInt64
			var blacklist, display, notifications sql.NullString
			if err := rows.Scan(&id, &version, &members, &minProfit, &blacklist, &display, &notifications); err != nil {
				t.Fatal(err)
			}
			if version.Int64 != 1 || members.Int64 != 0 || minProfit.Int64 != 4321 || blacklist.String != "[13190]" ||
				display.String != `{"theme":"system","timezone":"UTC"}` || notifications.String != `{"fills":true,"sound":false}` {
				t.Errorf("%s: %s preferences = v%v members=%v min_profit=%v blacklist=%v display=%v notifications=%v, want the configuration's version-1 row",
					when, id, version, members, minProfit, blacklist, display, notifications)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		var total int
		if err := got.QueryRow(`SELECT count(*) FROM user_preferences`).Scan(&total); err != nil || n != 2 || total != 2 {
			t.Errorf("%s: %d Accounts, %d preference rows (%v), want exactly one each for 2", when, n, total, err)
		}
	}
	assertUpgradedPreferences("after the upgrade")
	old := harness.OpenJournalDBAsIs(t, backups[0])
	if err := old.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 13 {
		t.Errorf("backup user_version = %d (%v), want 13", version, err)
	}

	// Opening the now-current journal again, under a different
	// configuration, is a no-op: no notice, no backup, no changed row.
	minProfit = 1
	w.WriteConfig(t, harness.Config{Members: &members, MinProfitPerSlot: &minProfit})
	res = w.RunRaw(t, "", float64(gradeNow), "accounts", "list")
	if res.ExitCode != 0 || contains(res.Stderr, "upgraded") {
		t.Fatalf("reopening: exit=%d stderr=%s", res.ExitCode, res.Stderr)
	}
	if all, _ := filepath.Glob(w.JournalPath() + ".v*-pre-v*"); len(all) != 1 {
		t.Errorf("backups after reopening = %v, want only the first", all)
	}
	assertUpgradedPreferences("after reopening")
}

func TestGradeJournalTooOldFails(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	db := harness.OpenJournalDB(t, w.JournalPath())
	harness.SeedUsersRows(t, db, []harness.User{{
		UserID: harness.DefaultOwnerID, Email: "owner@example.com", DisplayName: "Owner",
		Status: "active", Role: "user", CreatedAtMs: 1, UpdatedAtMs: 1,
	}})
	if _, err := db.Exec("PRAGMA user_version = 11"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	res := w.RunRaw(t, "", float64(gradeNow), "grade", "--user", harness.DefaultOwnerID)
	if res.ExitCode == 0 || !contains(res.Stderr, "version 11") {
		t.Fatalf("old journal was not refused: exit=%d stdout=%s stderr=%s", res.ExitCode, res.Stdout, res.Stderr)
	}
}

// TestJournalForeignKeyRejectsOrphanSuggestion: internal/journal sets
// `PRAGMA foreign_keys = ON` on every connect specifically because SQLite
// defaults this OFF -- without it, a `suggestions` row referencing a
// nonexistent `recommendations.recommendation_id` would insert silently, leaving an orphan with no
// parent Recommendation (no config, no git sha, no semantics to grade it under). This
// inserts directly against a connection carrying internal/journal's exact
// schema + pragma (harness.OpenJournalDB, which executes internal/journal's
// golden schema file) with a recommendation_id that has no matching `recommendations`
// row, and confirms SQLite actually rejects it. Under the owned schema the
// reference is COMPOSITE -- (user_id, recommendation_id) -> recommendations(user_id, recommendation_id) --
// so this also covers the case that matters most in a shared journal: a row
// whose owner exists but whose Recommendation belongs to somebody else.
func TestJournalForeignKeyRejectsOrphanSuggestion(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	harness.SeedUsersRows(t, db, []harness.User{{
		UserID: harness.DefaultOwnerID, Email: "owner@example.com", DisplayName: "Owner",
		Status: "active", Role: "user", CreatedAtMs: 1, UpdatedAtMs: 1,
	}})

	var runCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM recommendations").Scan(&runCount); err != nil {
		t.Fatalf("count Recommendations: %v", err)
	}
	if runCount != 0 {
		t.Fatalf("test setup: expected an empty Recommendations table, got %d rows", runCount)
	}

	_, err := db.Exec(
		`INSERT INTO suggestions
		 (user_id, character_id, recommendation_id, item_id, name, buy_price, sell_price, qty, net_unit, e_profit,
		  p_buy, p_sell, q, horizon_hours)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		harness.DefaultOwnerID, harness.CharacterOf(harness.DefaultOwnerID), 999999, 1, "Orphan", 10, 20, 5, 8.0, 40.0, 0.9, 0.9, 0.1, 4.0,
	)
	if err == nil {
		t.Fatal("expected an orphan suggestions row (recommendation_id with no matching recommendations row) to be rejected by " +
			"PRAGMA foreign_keys=ON, but the insert succeeded")
	}
	if !contains(err.Error(), "FOREIGN KEY") {
		t.Errorf("expected a foreign key constraint violation, got: %v", err)
	}
}

// TestGradeBuyWaitCalibration pins the buy-leg calibration end to end, the
// twin of the hold calibration `grade` has always reported: a journaled
// expected_buy_wait_h (schema v4) comes back out as `buy_wait_pred`, and
// the REALIZED wait is derived without any stored column at all -- it is
// the gap between the Recommendation (when the buy window opens) and the buy touch.
//
// The seeded market puts the bid at the buy price only in the bucket 30
// minutes after the Recommendation, so the realized wait is a known 0.5h against a
// journaled prediction of 0.1h. That gap is the whole point of the column:
// without it, an over-optimistic buy-leg time is invisible to `flip grade`,
// and the per-item slot cost that ranks the shortlist rests on it.
func TestGradeBuyWaitCalibration(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})

	// Align the Recommendation to a 5m boundary. Collected buckets are stored on
	// 300s boundaries, so an unaligned Recommendation start would report a realized
	// wait short by the misalignment (the touch is dated at its bucket, not
	// at the raw row timestamp) and make the arithmetic below unreadable.
	runTS := (gradeNow - 41*3600) / 300 * 300
	horizonS := int64(4 * 3600)
	sellWinS := int64(36 * 3600)

	// Flat market ABOVE the buy price, so no bucket touches it...
	rows := genGradeRows(994, runTS, runTS+horizonS+sellWinS, 105, 115, 0)
	// ...except the one 30 minutes in, which dips to the buy price and also
	// clears the sell, so the row grades as `filled` and lands in the
	// buy-filled population the wait median is taken over.
	touchTS := runTS + 1800
	for i := range rows {
		if rows[i].TS == touchTS {
			low, high := int64(100), int64(110)
			rows[i].AvgLowPrice, rows[i].AvgHighPrice = &low, &high
		}
	}
	w.SeedMarket(t, rows)
	w.SeedRecommendations(t, []harness.Recommendation{{RecommendationID: 41, CreatedAtMs: runTS * 1000, GitSHA: "a", Semantics: 8, ConfigJSON: map[string]any{}}})
	sw, wait := 36.0, 0.1
	w.SeedSuggestions(t, []harness.Suggestion{{
		RecommendationID: 41, ItemID: 994, Name: "Wait item", BuyPrice: 100, SellPrice: 110, Qty: 10,
		NetUnit: 8, EProfit: 80, PBuy: 0.9, PSell: 0.9, Q: 0.1, HorizonHours: 4,
		SellWindowHours: &sw, ExpectedBuyWaitH: &wait,
	}})

	res := w.MustRun(t, "", float64(gradeNow), "grade", "--json")
	var out struct {
		Rows []struct {
			ID               int64    `json:"id"`
			Status           string   `json:"status"`
			ExpectedBuyWaitH *float64 `json:"expected_buy_wait_h"`
			RealizedBuyWaitH *float64 `json:"realized_buy_wait_h"`
		} `json:"rows"`
		Calibration []struct {
			Semantics   int64    `json:"semantics"`
			BuyWaitPred *float64 `json:"buy_wait_pred"`
			BuyWaitReal *float64 `json:"buy_wait_real"`
		} `json:"calibration"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("parse grade json: %v\n%s", err, res.Stdout)
	}
	if len(out.Rows) != 1 {
		t.Fatalf("expected 1 graded row, got %d: %s", len(out.Rows), res.Stdout)
	}
	r := out.Rows[0]
	if r.ExpectedBuyWaitH == nil || *r.ExpectedBuyWaitH != 0.1 {
		t.Errorf("expected_buy_wait_h did not survive the journal round trip: %v", r.ExpectedBuyWaitH)
	}
	if r.RealizedBuyWaitH == nil {
		t.Fatalf("expected a realized buy wait on a %s row", r.Status)
	}
	if *r.RealizedBuyWaitH != 0.5 {
		t.Errorf("realized_buy_wait_h: got %v, want 0.5 (Recommendation -> the bucket 30 min later that touched the bid)", *r.RealizedBuyWaitH)
	}
	if len(out.Calibration) != 1 {
		t.Fatalf("expected one calibration stratum, got %d", len(out.Calibration))
	}
	c := out.Calibration[0]
	if c.BuyWaitPred == nil || *c.BuyWaitPred != 0.1 {
		t.Errorf("buy_wait_pred: got %v, want 0.1", c.BuyWaitPred)
	}
	if c.BuyWaitReal == nil || *c.BuyWaitReal != 0.5 {
		t.Errorf("buy_wait_real: got %v, want 0.5", c.BuyWaitReal)
	}
}

// TestGradeCalibrationStratifiedByTier: two suggestions journaled under the
// SAME recommendations.semantics but different trade-horizon tiers must never be
// blended into one calibration summary. A tier is a round-trip deadline
// covering both legs, split 50/50, so the tier is a row's stored
// horizon_hours * 120 -- the live web scheduler journals one Recommendation per
// configured tier on every tick, so a journal routinely holds several
// interleaved. A 30-minute fill rate and an 8-hour fill rate are different
// measurements of the market; pooled, they describe no tier.
//
// The 480-minute row also uses the pre-tier-style 4h/36h window, i.e. a
// tier (480) whose sell window does NOT match a 50/50 split -- historical
// rows must still be reported under their own derived tier rather than
// dropped or snapped to a configured one.
func TestGradeCalibrationStratifiedByTier(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})

	runTS := gradeNow - 41*3600

	// Short tier: 0.25h buy + 0.25h sell = a 30-minute round trip.
	shortSpan := int64(0.5 * 3600)
	w.SeedMarket(t, genGradeRows(981, runTS, runTS+shortSpan, 95, 115, 0))
	// Long tier: 4h buy (-> tier 480) + 36h sell.
	longSpan := int64(40 * 3600)
	w.SeedMarket(t, genGradeRows(982, runTS, runTS+longSpan, 95, 115, 0))

	w.SeedRecommendations(t, []harness.Recommendation{{RecommendationID: 51, CreatedAtMs: runTS * 1000, GitSHA: "a", Semantics: 6, ConfigJSON: map[string]any{}}})
	shortSell, longSell := 0.25, 36.0
	w.SeedSuggestions(t, []harness.Suggestion{
		{RecommendationID: 51, ItemID: 981, Name: "Tier30", BuyPrice: 100, SellPrice: 110, Qty: 10,
			NetUnit: 8, EProfit: 80, PBuy: 0.9, PSell: 0.9, Q: 0.1, HorizonHours: 0.25, SellWindowHours: &shortSell},
		{RecommendationID: 51, ItemID: 982, Name: "Tier480", BuyPrice: 100, SellPrice: 110, Qty: 10,
			NetUnit: 8, EProfit: 80, PBuy: 0.9, PSell: 0.9, Q: 0.1, HorizonHours: 4, SellWindowHours: &longSell},
	})

	res := w.MustRun(t, "", float64(gradeNow), "grade", "--json")
	var out struct {
		Rows []struct {
			ID          int `json:"id"`
			TierMinutes int `json:"tier_minutes"`
		} `json:"rows"`
		Calibration []calibrationJSON `json:"calibration"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("parse grade --json: %v\nstdout: %s", err, res.Stdout)
	}
	wantTier := map[int]int{981: 30, 982: 480}
	for _, r := range out.Rows {
		if want, ok := wantTier[r.ID]; ok && r.TierMinutes != want {
			t.Errorf("item %d: tier_minutes = %d, want %d", r.ID, r.TierMinutes, want)
		}
	}
	if len(out.Calibration) != 2 {
		t.Fatalf("expected 2 calibration strata (tiers 30 and 480 never blended under one semantics), got %d: %+v",
			len(out.Calibration), out.Calibration)
	}
	got := map[int]calibrationJSON{}
	for _, c := range out.Calibration {
		got[c.TierMinutes] = c
	}
	for _, tier := range []int{30, 480} {
		c, ok := got[tier]
		if !ok {
			t.Fatalf("missing the %d-minute stratum: %+v", tier, out.Calibration)
		}
		if c.Semantics != 6 {
			t.Errorf("tier %d: semantics = %d, want 6 (semantics slicing must survive the tier axis)", tier, c.Semantics)
		}
		if c.Scored != 1 {
			t.Errorf("tier %d: scored = %d, want 1 (its own row only)", tier, c.Scored)
		}
	}
}
