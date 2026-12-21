package main

import (
	"encoding/csv"
	"fmt"
	"os"
	"sort"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/zachjustice/quality-flipping-algorithm/internal/clock"
	"github.com/zachjustice/quality-flipping-algorithm/internal/grade"
)

type jsonGradedRow struct {
	// RecommendationID is the Recommendation's opaque identity; CreatedAtMs is when it happened.
	// They are separate fields because they are separate facts -- a
	// consumer must never have to read an identifier as a time.
	RecommendationID   int64  `json:"run_id"`
	CreatedAtMs        int64  `json:"created_at_ms"`
	ScoreGeneratedAtMs *int64 `json:"score_generated_at_ms"`
	// ScoreAgeMs is the freshness of the scores at request time
	// (created_at_ms - score_generated_at_ms), null when the score time is
	// unknown. The grading window still opens at created_at_ms.
	ScoreAgeMs *int64 `json:"score_age_ms"`
	// Semantics is the Recommendation's semantics, so a row can be put in its
	// calibration stratum without a second lookup.
	Semantics int64 `json:"semantics"`
	// PollingCopy marks a served row whose exposure an earlier poll of the
	// same Market Snapshot already holds; calibration does not count it.
	PollingCopy bool   `json:"polling_copy"`
	Item        string `json:"item"`
	ID          int64  `json:"id"`
	Buy         int64  `json:"buy"`
	Sell        int64  `json:"sell"`
	Qty         int64  `json:"qty"`
	// TierMinutes is the round-trip deadline this suggestion was scored
	// under (grade.TierMinutesOf), derived from its own stored
	// horizon_hours -- so a journal spanning several tiers stays readable
	// row by row, not only in the aggregate.
	TierMinutes      int      `json:"tier_minutes"`
	Status           string   `json:"status"`
	PBuy             float64  `json:"p_buy"`
	PSell            float64  `json:"p_sell"`
	PBuyLCB          *float64 `json:"p_buy_lcb"`
	PSellLCB         *float64 `json:"p_sell_lcb"`
	EssBuy           *float64 `json:"ess_buy"`
	EssSell          *float64 `json:"ess_sell"`
	SellWindowHours  *float64 `json:"sell_window_hours"`
	ExpectedHoldH    *float64 `json:"expected_hold_h"`
	RealizedHoldH    *float64 `json:"realized_hold_h"`
	ExpectedBuyWaitH *float64 `json:"expected_buy_wait_h"`
	RealizedBuyWaitH *float64 `json:"realized_buy_wait_h"`
	EProfit          float64  `json:"e_profit"`
	// TouchImputedProfit is grade's touch diagnostic, never realized profit
	// (grade.TouchDiagnosticVersion).
	TouchImputedProfit float64 `json:"touch_imputed_profit"`
	Coverage           float64 `json:"coverage"`
}

// jsonCalibration is one (semantics, tier) stratum. Both keys are emitted:
// a consumer that groups on semantics alone would blend a 30-minute fill
// rate with an 8-hour one (see internal/grade's package doc).
type jsonCalibration struct {
	Semantics          int64    `json:"semantics"`
	TierMinutes        int      `json:"tier_minutes"`
	Scored             int      `json:"scored"`
	NoData             int      `json:"no_data"`
	PBuyPred           float64  `json:"p_buy_pred"`
	PBuyReal           float64  `json:"p_buy_real"`
	PSellPred          float64  `json:"p_sell_pred"`
	PSellReal          float64  `json:"p_sell_real"`
	HoldPred           *float64 `json:"hold_pred"`
	HoldReal           *float64 `json:"hold_real"`
	BuyWaitPred        *float64 `json:"buy_wait_pred"`
	BuyWaitReal        *float64 `json:"buy_wait_real"`
	ProfitExpected     float64  `json:"profit_expected"`
	ProfitTouchImputed float64  `json:"profit_touch_imputed"`
	// PollingCopies is how many graded rows this stratum did not count
	// because they repeat an exposure (grade.CalibrationByStratum).
	PollingCopies int `json:"polling_copies"`
}

type jsonDecisionCalibration struct {
	Semantics       int64    `json:"semantics"`
	TierMinutes     int      `json:"tier_minutes"`
	Action          string   `json:"action"`
	Samples         int      `json:"samples"`
	NoData          int      `json:"no_data"`
	Linked          int      `json:"linked"`
	Unlinked        int      `json:"unlinked"`
	BuySamples      int      `json:"buy_samples"`
	SellSamples     int      `json:"sell_samples"`
	BuyPredSamples  int      `json:"buy_pred_samples"`
	SellPredSamples int      `json:"sell_pred_samples"`
	BuyPredLCB      *float64 `json:"buy_pred_lcb"`
	BuyRealized     *float64 `json:"buy_realized"`
	BuyGap          *float64 `json:"buy_gap"`
	BuyWilsonLow    float64  `json:"buy_wilson_low"`
	BuyWilsonHigh   float64  `json:"buy_wilson_high"`
	SellPredLCB     *float64 `json:"sell_pred_lcb"`
	SellRealized    *float64 `json:"sell_realized"`
	SellGap         *float64 `json:"sell_gap"`
	SellWilsonLow   float64  `json:"sell_wilson_low"`
	SellWilsonHigh  float64  `json:"sell_wilson_high"`
}

type jsonGradeOut struct {
	// TouchDiagnosticVersion versions every touch_imputed_profit and
	// profit_touch_imputed in the object.
	TouchDiagnosticVersion int                       `json:"touch_diagnostic_version"`
	Rows                   []jsonGradedRow           `json:"rows"`
	Calibration            []jsonCalibration         `json:"calibration"`
	DecisionCalibration    []jsonDecisionCalibration `json:"decision_calibration"`
	Pending                int                       `json:"pending"`
}

func realizedHoldH(g grade.GradedSuggestion) *float64 {
	if g.BuyTouchTS == nil || g.SellTouchTS == nil {
		return nil
	}
	v := round2(float64(*g.SellTouchTS-*g.BuyTouchTS) / 3600.0)
	return &v
}

// realizedBuyWaitH is the buy leg's twin of realizedHoldH: hours from the
// Recommendation (when the buy window opens) to the buy touch. nil when the buy never
// touched.
func realizedBuyWaitH(g grade.GradedSuggestion) *float64 {
	if g.BuyTouchTS == nil {
		return nil
	}
	v := round2(float64(*g.BuyTouchTS-g.RecommendationCreatedAtMs/1000) / 3600.0)
	return &v
}

func gradedRowToJSON(g grade.GradedSuggestion) jsonGradedRow {
	s := g.Sug
	return jsonGradedRow{
		RecommendationID: s.RecommendationID, CreatedAtMs: g.RecommendationCreatedAtMs, ScoreGeneratedAtMs: g.ScoreGeneratedAtMs,
		ScoreAgeMs: g.ScoreAgeMs(), Semantics: g.Semantics, PollingCopy: g.PollingCopy, Item: s.Name, ID: s.ItemID,
		Buy: s.BuyPrice, Sell: s.SellPrice, Qty: s.Qty,
		TierMinutes: grade.TierMinutesOf(s),
		Status:      string(g.Status), PBuy: s.PBuy, PSell: s.PSell, PBuyLCB: s.PBuyLCB, PSellLCB: s.PSellLCB,
		EssBuy: s.EssBuy, EssSell: s.EssSell, SellWindowHours: s.SellWindowHours, ExpectedHoldH: s.ExpectedHoldH,
		RealizedHoldH: realizedHoldH(g), ExpectedBuyWaitH: s.ExpectedBuyWaitH,
		RealizedBuyWaitH: realizedBuyWaitH(g),
		EProfit:          round0(s.EProfit), TouchImputedProfit: round0(g.TouchImputedProfit),
		Coverage: round3(g.Coverage),
	}
}

func calibrationToJSON(k grade.CalibrationKey, summ grade.CalibrationSummary) jsonCalibration {
	return jsonCalibration{
		Semantics: k.Semantics, TierMinutes: k.TierMinutes, Scored: summ.N, NoData: summ.NoData,
		PBuyPred: summ.PredPBuy, PBuyReal: summ.RealPBuy,
		PSellPred: summ.PredPSell, PSellReal: summ.RealPSell,
		HoldPred: summ.PredHoldH, HoldReal: summ.RealHoldH,
		BuyWaitPred: summ.PredBuyWaitH, BuyWaitReal: summ.RealBuyWaitH,
		ProfitExpected: summ.ExpectedProfit, ProfitTouchImputed: summ.TouchImputedProfit,
		PollingCopies: summ.PollingCopies,
	}
}

func decisionCalibrationToJSON(k grade.DecisionCalibrationKey, s grade.DecisionCalibrationSummary) jsonDecisionCalibration {
	// A realized rate exists whenever a leg has samples; a predicted LCB and
	// its gap only when some sample stored one.
	var bp, br, bg, sp, sr, sg *float64
	if s.BuyN > 0 {
		br = &s.BuyRealized
	}
	if s.SellN > 0 {
		sr = &s.SellRealized
	}
	if s.BuyPredN() > 0 {
		bp, bg = &s.BuyPredLCB, &s.BuyGap
	}
	if s.SellPredN() > 0 {
		sp, sg = &s.SellPredLCB, &s.SellGap
	}
	return jsonDecisionCalibration{Semantics: k.Semantics, TierMinutes: k.TierMinutes, Action: k.Action, Samples: s.N, NoData: s.NoData, Linked: s.Linked, Unlinked: s.Unlinked,
		BuySamples: s.BuyN, SellSamples: s.SellN, BuyPredSamples: s.BuyPredN(), SellPredSamples: s.SellPredN(), BuyPredLCB: bp, BuyRealized: br,
		BuyGap: bg, BuyWilsonLow: s.BuyWilsonLow, BuyWilsonHigh: s.BuyWilsonHigh,
		SellPredLCB: sp, SellRealized: sr, SellGap: sg,
		SellWilsonLow: s.SellWilsonLow, SellWilsonHigh: s.SellWilsonHigh}
}

func round0(v float64) float64 { return float64(int64(v + sign(v)*0.5)) }
func sign(v float64) float64 {
	if v < 0 {
		return -1
	}
	return 1
}

func sortedDecisionCalibration(groups map[grade.DecisionCalibrationKey]grade.DecisionCalibrationSummary) []jsonDecisionCalibration {
	keys := make([]grade.DecisionCalibrationKey, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Semantics != keys[j].Semantics {
			return keys[i].Semantics < keys[j].Semantics
		}
		if keys[i].TierMinutes != keys[j].TierMinutes {
			return keys[i].TierMinutes < keys[j].TierMinutes
		}
		return keys[i].Action < keys[j].Action
	})
	out := make([]jsonDecisionCalibration, 0, len(keys))
	for _, k := range keys {
		out = append(out, decisionCalibrationToJSON(k, groups[k]))
	}
	return out
}

func newGradeCmd() *cobra.Command {
	var configPath string
	var userID, characterID string
	var sinceHours float64
	var csvOut string
	var jsonOutput bool

	cmd := &cobra.Command{
		Use:   "grade",
		Short: "Score past journaled suggestions against collected 5m data",
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	addPortfolioFlags(cmd, &userID, &characterID)
	cmd.Flags().Float64Var(&sinceHours, "since-hours", 0, "Only grade Recommendations from the last N hours")
	cmd.Flags().StringVar(&csvOut, "csv", "", "Also write per-suggestion grades to CSV")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Print one JSON object instead of the report")

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		cfg, err := resolveConfig(configPath, 0, false, 0, false, nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		owner, err := resolvePortfolioOwner(cfg, userID, characterID)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		var sinceHoursPtr *float64
		if cmd.Flags().Changed("since-hours") {
			sinceHoursPtr = &sinceHours
		}

		graded, pending, err := grade.GradeAll(cfg, owner, sinceHoursPtr, clock.Now())
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		decisionByGroup, err := grade.DecisionCalibration(cfg, owner, sinceHours, clock.Now())
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		if len(graded) == 0 && len(pending) == 0 && len(decisionByGroup) == 0 {
			if jsonOutput {
				printJSON(jsonGradeOut{TouchDiagnosticVersion: grade.TouchDiagnosticVersion, Rows: []jsonGradedRow{}, Calibration: []jsonCalibration{}, DecisionCalibration: []jsonDecisionCalibration{}, Pending: 0})
			} else {
				fmt.Println("No journaled suggestions found for this Character.")
			}
			return nil
		}

		if jsonOutput {
			byStratum, err := grade.CalibrationByStratum(cfg, owner, graded)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			keys := make([]grade.CalibrationKey, 0, len(byStratum))
			for k, summ := range byStratum {
				if summ.N > 0 {
					keys = append(keys, k)
				}
			}
			sortCalibrationKeys(keys)
			cal := make([]jsonCalibration, 0, len(keys))
			for _, k := range keys {
				cal = append(cal, calibrationToJSON(k, byStratum[k]))
			}
			rows := make([]jsonGradedRow, 0, len(graded))
			for _, g := range graded {
				rows = append(rows, gradedRowToJSON(g))
			}
			groups := sortedDecisionCalibration(decisionByGroup)
			printJSON(jsonGradeOut{TouchDiagnosticVersion: grade.TouchDiagnosticVersion, Rows: rows, Calibration: cal, DecisionCalibration: groups, Pending: len(pending)})
			return nil
		}

		// Grouped by trade-horizon tier, ascending: a 30-minute round trip
		// and an 8-hour one are different measurements, so reading them
		// interleaved by timestamp invites exactly the pooling
		// internal/grade refuses to do in its aggregates.
		byTier, tiers := groupGradedByTier(graded)
		fmt.Printf("Touch diagnostic v%d: touch-imputed profit credits the whole quantity at the quoted prices when both touch, "+
			"and marks it at the last bid when only the buy does. It is not realized profit; `flip backtest` reports sold profit.\n",
			grade.TouchDiagnosticVersion)
		for _, tier := range tiers {
			fmt.Printf("Suggestion grades, %s tier (oldest first)\n", tierLabel(tier))
			for _, g := range byTier[tier] {
				s := g.Sug
				dt := time.UnixMilli(g.RecommendationCreatedAtMs).UTC().Format("01-02 15:04")
				fmt.Printf("%s\t%s\t%d\t%d\t%d\t%s\t%.0f%%\t%.0f%%\t%s\t%s\t%.0f%%\n",
					dt, s.Name, s.BuyPrice, s.SellPrice, s.Qty, g.Status, s.PBuy*100, s.PSell*100,
					fmtGP(s.EProfit), touchImputedStr(g), g.Coverage*100)
			}
		}

		byStratum, err := grade.CalibrationByStratum(cfg, owner, graded)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		keys := make([]grade.CalibrationKey, 0, len(byStratum))
		for k := range byStratum {
			keys = append(keys, k)
		}
		sortCalibrationKeys(keys)
		for _, k := range keys {
			summ := byStratum[k]
			if summ.N == 0 {
				continue
			}
			holdPred := "-"
			if summ.PredHoldH != nil {
				holdPred = fmt.Sprintf("%.1fh", *summ.PredHoldH)
			}
			holdReal := "-"
			if summ.RealHoldH != nil {
				holdReal = fmt.Sprintf("%.1fh", *summ.RealHoldH)
			}
			fmt.Printf("Calibration (semantics %d, %s tier) over %d scored exposures (%d lacked data, %d polling copies not counted):\n",
				k.Semantics, tierLabel(k.TierMinutes), summ.N, summ.NoData, summ.PollingCopies)
			fmt.Printf("  P(buy):  predicted %.0f%%  realized %.0f%%\n", summ.PredPBuy*100, summ.RealPBuy*100)
			fmt.Printf("  P(sell|buy): predicted %.0f%%  realized %.0f%%\n", summ.PredPSell*100, summ.RealPSell*100)
			waitPred, waitReal := "-", "-"
			if summ.PredBuyWaitH != nil {
				waitPred = fmt.Sprintf("%.2fh", *summ.PredBuyWaitH)
			}
			if summ.RealBuyWaitH != nil {
				waitReal = fmt.Sprintf("%.2fh", *summ.RealBuyWaitH)
			}
			fmt.Printf("  Buy wait: predicted %s  realized %s (median over buy-filled rows; predicted is blank before schema v4)\n", waitPred, waitReal)
			fmt.Printf("  Hold: predicted %s  realized %s (median over filled round trips)\n", holdPred, holdReal)
			fmt.Printf("  Profit: expected %s  touch-imputed %s (touch diagnostic v%d; buy_only rows use an end-of-horizon exit mark)\n",
				fmtGP(summ.ExpectedProfit), fmtGP(summ.TouchImputedProfit), grade.TouchDiagnosticVersion)
		}
		groups := sortedDecisionCalibration(decisionByGroup)
		for _, g := range groups {
			fmt.Printf("Decision calibration (semantics %d, %s tier, %s; %d samples, %d incomplete, %d linked, %d unlinked):\n",
				g.Semantics, tierLabel(g.TierMinutes), g.Action, g.Samples, g.NoData, g.Linked, g.Unlinked)
			fmt.Printf("  Buy touch: predicted LCB %s  realized %.0f%%  gap %s  Wilson %.0f–%.0f%%\n", pctOrUnavailable(g.BuyPredSamples, g.BuyPredLCB), valueOrZero(g.BuyRealized)*100, signedPctOrUnavailable(g.BuyPredSamples, g.BuyGap), g.BuyWilsonLow*100, g.BuyWilsonHigh*100)
			fmt.Printf("  Sell touch | buy: predicted LCB %s  realized %.0f%%  gap %s  Wilson %.0f–%.0f%%\n", pctOrUnavailable(g.SellPredSamples, g.SellPredLCB), valueOrZero(g.SellRealized)*100, signedPctOrUnavailable(g.SellPredSamples, g.SellGap), g.SellWilsonLow*100, g.SellWilsonHigh*100)
		}
		if len(pending) > 0 {
			fmt.Printf("%d suggestions still inside their horizon; re-run later to grade them.\n", len(pending))
		}

		if csvOut != "" {
			if err := writeGradeCSV(csvOut, graded); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			fmt.Printf("Wrote %s\n", csvOut)
		}
		return nil
	}

	return cmd
}

func pctOrUnavailable(n int, v *float64) string {
	if n == 0 || v == nil {
		return "-"
	}
	return fmt.Sprintf("%.0f%%", *v*100)
}
func signedPctOrUnavailable(n int, v *float64) string {
	if n == 0 || v == nil {
		return "-"
	}
	return fmt.Sprintf("%+.0f%%", *v*100)
}
func valueOrZero(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}

func touchImputedStr(g grade.GradedSuggestion) string {
	if g.Status == grade.StatusNoData {
		return "-"
	}
	return fmtGP(g.TouchImputedProfit)
}

var gradeCSVHeader = []string{"run_id", "created_at_ms", "item", "id", "buy", "sell", "qty", "status",
	"p_buy", "p_sell", "p_buy_lcb", "p_sell_lcb",
	"ess_buy", "ess_sell", "sell_window_hours", "expected_hold_h",
	// touch_imputed_profit is the touch diagnostic, renamed in place from
	// realized_profit: it never was realized, and a consumer reading the
	// old name should fail rather than keep calling it that.
	"realized_hold_h", "e_profit", "touch_imputed_profit", "coverage",
	// Appended (schema v4), deliberately at the END rather than beside the
	// hold columns they mirror: this header is a machine contract, and
	// appending keeps every existing column at the index a consumer
	// already reads it from.
	"expected_buy_wait_h", "realized_buy_wait_h",
	// tier_minutes exists so a consumer can SEPARATE rows by the
	// round-trip deadline they were scored under: rows from different
	// tiers are different measurements, and a CSV without this column is
	// exactly the artifact that lets an analysis pool them and never
	// notice. Appended at the end for the same index-stability reason as
	// the v4 columns above.
	"tier_minutes",
	// score_generated_at_ms is the Recommendation's separate, nullable
	// score-generation time -- distinct from both run_id (opaque
	// identity) and created_at_ms (the Recommendation's event time). Appended at the
	// end for the same index-stability reason as the columns above.
	"score_generated_at_ms",
	// semantics, score_age_ms (created_at_ms - score_generated_at_ms, the
	// scores' freshness) and polling_copy (a served row whose
	// Market Snapshot exposure an earlier poll already holds) let a consumer
	// stratify and deduplicate exactly as `flip grade` does. Appended for
	// the same reason again.
	"semantics", "score_age_ms", "polling_copy",
	// The touch diagnostic's contract version, on every row so a file read
	// on its own still says what touch_imputed_profit means.
	"touch_diagnostic_version"}

func writeGradeCSV(path string, graded []grade.GradedSuggestion) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	defer w.Flush()
	if err := w.Write(gradeCSVHeader); err != nil {
		return err
	}
	optF := func(v *float64) string {
		if v == nil {
			return ""
		}
		return formatFloat(*v)
	}
	optI := func(v *int64) string {
		if v == nil {
			return ""
		}
		return strconv.FormatInt(*v, 10)
	}
	for _, g := range graded {
		s := g.Sug
		realized := ""
		if h := realizedHoldH(g); h != nil {
			realized = formatFloat(*h)
		}
		row := []string{
			strconv.FormatInt(s.RecommendationID, 10), strconv.FormatInt(g.RecommendationCreatedAtMs, 10),
			s.Name, strconv.FormatInt(s.ItemID, 10),
			strconv.FormatInt(s.BuyPrice, 10), strconv.FormatInt(s.SellPrice, 10), strconv.FormatInt(s.Qty, 10),
			string(g.Status),
			formatFloat(s.PBuy), formatFloat(s.PSell),
			optF(s.PBuyLCB), optF(s.PSellLCB),
			optF(s.EssBuy), optF(s.EssSell),
			optF(s.SellWindowHours), optF(s.ExpectedHoldH),
			realized,
			formatFloat(round0(s.EProfit)), formatFloat(round0(g.TouchImputedProfit)),
			formatFloat(round3(g.Coverage)),
			optF(s.ExpectedBuyWaitH), optF(realizedBuyWaitH(g)),
			strconv.Itoa(grade.TierMinutesOf(s)),
			optI(g.ScoreGeneratedAtMs),
			strconv.FormatInt(g.Semantics, 10), optI(g.ScoreAgeMs()), strconv.FormatBool(g.PollingCopy),
			strconv.Itoa(grade.TouchDiagnosticVersion),
		}
		if err := w.Write(row); err != nil {
			return err
		}
	}
	return nil
}

// tierLabel renders a tier for the report. Tier 0 is the "unknown" bucket:
// a Recommendation whose config_json carried no readable horizon_hours, which can only
// come from a malformed or pre-tier journal row. It is printed rather than
// hidden — an unreadable stratum is a fact about the journal.
func tierLabel(minutes int) string {
	if minutes <= 0 {
		return "unknown"
	}
	return fmt.Sprintf("%dm", minutes)
}

// sortCalibrationKeys orders strata semantics-major, tier-minor, so the
// report reads as one block per code generation and, inside it, tiers
// ascending from the quickest round trip to the longest.
func sortCalibrationKeys(keys []grade.CalibrationKey) {
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Semantics != keys[j].Semantics {
			return keys[i].Semantics < keys[j].Semantics
		}
		return keys[i].TierMinutes < keys[j].TierMinutes
	})
}

// groupGradedByTier buckets graded suggestions by their own stored tier,
// preserving the input order (oldest first) inside each bucket, and returns
// the tiers ascending. Rows whose tier matches nothing currently configured
// keep their own bucket rather than being snapped to a neighbour.
func groupGradedByTier(graded []grade.GradedSuggestion) (map[int][]grade.GradedSuggestion, []int) {
	byTier := map[int][]grade.GradedSuggestion{}
	for _, g := range graded {
		t := grade.TierMinutesOf(g.Sug)
		byTier[t] = append(byTier[t], g)
	}
	tiers := make([]int, 0, len(byTier))
	for t := range byTier {
		tiers = append(tiers, t)
	}
	sort.Ints(tiers)
	return byTier, tiers
}
