package main

import (
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/zachjustice/quality-flipping-algorithm/internal/calibrate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

type jsonSweepPoint struct {
	C    float64 `json:"c"`
	MAE  float64 `json:"mae"`
	Bias float64 `json:"bias"`
}

type jsonSensitivity struct {
	N        int              `json:"n"`
	Spearman float64          `json:"spearman"`
	Sweep    []jsonSweepPoint `json:"sweep"`
	Note     string           `json:"note"`
}

type jsonBiasBound struct {
	C    float64 `json:"c"`
	Low  float64 `json:"bias_low"`
	High float64 `json:"bias_high"`
}

type jsonInterval struct {
	Low  float64 `json:"low"`
	High float64 `json:"high"`
}

type jsonCohorts struct {
	CompletedWithin int `json:"completed_within_window"`
	CancelledWithin int `json:"cancelled_before_horizon"`
	CompletedAfter  int `json:"completed_after_horizon"`
	CancelledAfter  int `json:"cancelled_after_horizon"`
	StillOpen       int `json:"still_open"`
}

type jsonHorizonCohorts struct {
	Exact              int `json:"exact"`
	Bounded            int `json:"bounded"`
	ObservationGaps    int `json:"observation_gaps"`
	EarlyCancellations int `json:"early_cancellations"`
	LegacyOffers       int `json:"legacy_offers"`
}

type jsonLegacyDiagnostic struct {
	N          int              `json:"n"`
	NItems     int              `json:"n_items"`
	Spearman   float64          `json:"spearman"`
	Sweep      []jsonSweepPoint `json:"sweep"`
	ZeroBias   *float64         `json:"zero_bias_rate,omitempty"`
	ZeroBiasCI *jsonInterval    `json:"zero_bias_ci,omitempty"`
}

type jsonFillBounds struct {
	N    int     `json:"n"`
	Low  float64 `json:"low"`
	High float64 `json:"high"`
}

type jsonExecution struct {
	Passive    int `json:"passive"`
	Marketable int `json:"marketable"`
	Unknown    int `json:"unknown"`
}

type jsonSuggested struct {
	ActualPriceMean       float64 `json:"actual_price_mean"`
	Linked                int     `json:"linked"`
	Unlinked              int     `json:"unlinked"`
	LinkedActualPriceMean float64 `json:"linked_actual_price_mean"`
	SuggestedPriceMean    float64 `json:"suggested_price_mean"`
	PriceAbove            int     `json:"price_above_suggested"`
	PriceAt               int     `json:"price_at_suggested"`
	PriceBelow            int     `json:"price_below_suggested"`
	QtyAbove              int     `json:"qty_above_suggested"`
	QtyAt                 int     `json:"qty_at_suggested"`
	QtyBelow              int     `json:"qty_below_suggested"`
}

type jsonOrderSize struct {
	Min    int64   `json:"min"`
	Median float64 `json:"median"`
	Max    int64   `json:"max"`
}

// jsonContext's semantics and tier_minutes are null for Offers no Decision
// links.
type jsonContext struct {
	Semantics   *int64 `json:"semantics"`
	TierMinutes *int   `json:"tier_minutes"`
	Offers      int    `json:"offers"`
}

type jsonConcentration struct {
	Items           int     `json:"items"`
	Days            int     `json:"days"`
	ItemDays        int     `json:"item_days"`
	TopItemShare    float64 `json:"top_item_share"`
	TopDayShare     float64 `json:"top_day_share"`
	TopItemDayShare float64 `json:"top_item_day_share"`
}

type jsonMoney struct {
	MatchedQty     int64 `json:"matched_qty"`
	BuyCost        int64 `json:"buy_cost"`
	SellRevenueNet int64 `json:"sell_revenue_net"`
	Tax            int64 `json:"tax"`
	Profit         int64 `json:"profit"`
}

type jsonStratum struct {
	Origin          string            `json:"origin"`
	Outcome         string            `json:"outcome"`
	Offers          int               `json:"offers"`
	ObservationGaps int               `json:"observation_gaps"`
	LegacyEvidence  int               `json:"legacy_evidence"`
	Repriced        int               `json:"repriced"`
	Fill            jsonFillBounds    `json:"horizon_fill_fraction"`
	Execution       jsonExecution     `json:"execution"`
	Suggested       jsonSuggested     `json:"actual_vs_suggested"`
	OrderSize       jsonOrderSize     `json:"order_size"`
	Contexts        []jsonContext     `json:"recommendation_contexts"`
	Concentration   jsonConcentration `json:"concentration"`
	Money           jsonMoney         `json:"observed_money"`
}

// jsonClusterBootstrap's intervals are null exactly when unsupported_reason
// names why none is reported.
type jsonClusterBootstrap struct {
	Scheme            string        `json:"scheme"`
	Clusters          int           `json:"clusters"`
	Replicates        int           `json:"replicates"`
	Failed            int           `json:"failed_resamples"`
	NoRoot            int           `json:"no_root_resamples"`
	Supported         bool          `json:"supported"`
	UnsupportedReason *string       `json:"unsupported_reason"`
	Lower             *jsonInterval `json:"censoring_low_sampling_interval"`
	Upper             *jsonInterval `json:"censoring_high_sampling_interval"`
}

type jsonCalibrationEstimate struct {
	Pooled    bool                   `json:"pooled"`
	Contexts  []jsonContext          `json:"recommendation_contexts"`
	Offers    int                    `json:"offers"`
	Exact     int                    `json:"exact"`
	Bounded   int                    `json:"bounded"`
	Exposures int                    `json:"exposures"`
	Decisions int                    `json:"decisions"`
	Unlinked  int                    `json:"unlinked"`
	Censoring *jsonInterval          `json:"censoring_bounds"`
	Sampling  []jsonClusterBootstrap `json:"sampling"`
}

func intervalToJSON(iv *calibrate.Interval) *jsonInterval {
	if iv == nil {
		return nil
	}
	return &jsonInterval{Low: round(iv.Low, 4), High: round(iv.High, 4)}
}

func contextsToJSON(contexts []calibrate.RecommendationContext) []jsonContext {
	out := make([]jsonContext, len(contexts))
	for i, c := range contexts {
		out[i] = jsonContext{Offers: c.Offers}
		if c.Linked {
			semantics, tier := c.Semantics, c.TierMinutes
			out[i].Semantics, out[i].TierMinutes = &semantics, &tier
		}
	}
	return out
}

func estimatesToJSON(estimates []calibrate.Estimate) []jsonCalibrationEstimate {
	out := make([]jsonCalibrationEstimate, len(estimates))
	for i, e := range estimates {
		sampling := make([]jsonClusterBootstrap, len(e.Sampling))
		for j, b := range e.Sampling {
			sampling[j] = jsonClusterBootstrap{
				Scheme: b.Scheme, Clusters: b.Clusters, Replicates: b.Replicates, Failed: b.Failed, NoRoot: b.NoRoot,
				Supported: b.Unsupported == "", Lower: intervalToJSON(b.Lower), Upper: intervalToJSON(b.Upper),
			}
			if b.Unsupported != "" {
				reason := b.Unsupported
				sampling[j].UnsupportedReason = &reason
			}
		}
		out[i] = jsonCalibrationEstimate{
			Pooled: e.Pooled, Contexts: contextsToJSON(e.Contexts), Offers: e.Offers, Exact: e.Exact, Bounded: e.Bounded,
			Exposures: e.Exposures, Decisions: e.Decisions, Unlinked: e.Unlinked,
			Censoring: intervalToJSON(e.Censoring), Sampling: sampling,
		}
	}
	return out
}

func strataToJSON(strata []calibrate.Stratum) []jsonStratum {
	out := make([]jsonStratum, len(strata))
	for i, s := range strata {
		g := s.Suggested
		out[i] = jsonStratum{
			Origin: s.Origin, Outcome: s.Outcome, Offers: s.Offers,
			ObservationGaps: s.ObservationGaps, LegacyEvidence: s.LegacyEvidence, Repriced: s.Repriced,
			Fill:      jsonFillBounds{N: s.Fill.N, Low: round(s.Fill.Low, 4), High: round(s.Fill.High, 4)},
			Execution: jsonExecution{Passive: s.Execution.Passive, Marketable: s.Execution.Marketable, Unknown: s.Execution.Unknown},
			Suggested: jsonSuggested{
				ActualPriceMean: round(g.ActualPriceMean, 4), Linked: g.Linked, Unlinked: g.Unlinked,
				LinkedActualPriceMean: round(g.LinkedActualPriceMean, 4), SuggestedPriceMean: round(g.SuggestedPriceMean, 4),
				PriceAbove: g.PriceAbove, PriceAt: g.PriceAt, PriceBelow: g.PriceBelow,
				QtyAbove: g.QtyAbove, QtyAt: g.QtyAt, QtyBelow: g.QtyBelow,
			},
			OrderSize: jsonOrderSize{Min: s.OrderSize.Min, Median: s.OrderSize.Median, Max: s.OrderSize.Max},
			Contexts:  contextsToJSON(s.Contexts),
			Concentration: jsonConcentration{
				Items: s.Concentration.Items, Days: s.Concentration.Days, ItemDays: s.Concentration.ItemDays,
				TopItemShare:    round(s.Concentration.TopItemShare, 4),
				TopDayShare:     round(s.Concentration.TopDayShare, 4),
				TopItemDayShare: round(s.Concentration.TopItemDayShare, 4),
			},
			Money: jsonMoney{
				MatchedQty: s.Money.MatchedQty, BuyCost: s.Money.BuyCost, SellRevenueNet: s.Money.SellRevenueNet,
				Tax: s.Money.Tax, Profit: s.Money.Profit,
			},
		}
	}
	return out
}

type jsonLeg struct {
	Selection *calibrate.SelectionCounts `json:"selection_counts,omitempty"`
	// The original fields remain the legacy completed-within diagnostic for
	// compatibility. Explicit reconstructed fields below drive the new audit.
	N                int                  `json:"n"`
	NItems           int                  `json:"n_items"`
	Spearman         float64              `json:"spearman"`
	Sweep            []jsonSweepPoint     `json:"sweep"`
	NCensored        int                  `json:"n_censored"`
	Discards         map[string]int       `json:"discards"`
	Cohorts          jsonCohorts          `json:"cohorts"`
	Horizon          jsonHorizonCohorts   `json:"horizon_cohorts"`
	ExactN           int                  `json:"exact_horizon_n"`
	BoundedN         int                  `json:"bounded_horizon_n"`
	NSelectedItems   int                  `json:"selected_item_count"`
	NItemDayClusters int                  `json:"selected_item_day_clusters"`
	ExactSpearman    float64              `json:"exact_horizon_spearman"`
	ExactSweep       []jsonSweepPoint     `json:"exact_horizon_sweep"`
	BoundsN          int                  `json:"bias_bounds_n"`
	Bounds           []jsonBiasBound      `json:"bias_bounds"`
	ZeroBias         *float64             `json:"completed_cohort_zero_bias_rate,omitempty"`
	ZeroBiasCI       *jsonInterval        `json:"completed_cohort_zero_bias_ci,omitempty"`
	ExactZeroBias    *float64             `json:"exact_horizon_zero_bias_rate,omitempty"`
	ExactZeroBiasCI  *jsonInterval        `json:"exact_horizon_zero_bias_ci,omitempty"`
	RateBounds       *jsonInterval        `json:"zero_bias_capture_rate_interval,omitempty"`
	Legacy           jsonLegacyDiagnostic `json:"legacy_completed_within_diagnostic"`
	Warning          string               `json:"warning"`
	Sensitivity      *jsonSensitivity     `json:"censored_linear_proxy_sensitivity,omitempty"`
	// Strata hold every counted Offer on the leg, once, by origin and
	// outcome -- including the discards and early cancellations above.
	Strata []jsonStratum `json:"strata"`
	// Estimates report censoring bounds and clustered sampling intervals as
	// separate fields: the pooled leg first, then one per context.
	Estimates []jsonCalibrationEstimate `json:"estimates"`
}

type jsonCalibrateOut struct {
	Selection *calibrate.Selection `json:"selection,omitempty"`
	// HorizonHours is retained as the buy-horizon compatibility alias.
	HorizonHours     float64 `json:"horizon_hours"`
	BuyHorizonHours  float64 `json:"buy_horizon_hours"`
	SellHorizonHours float64 `json:"sell_horizon_hours"`
	// Evidence counts observation evidence excluded
	// from timing; see journal.TimingExclusions.
	Evidence journal.TimingExclusions `json:"evidence_exclusions"`
	Buy      jsonLeg                  `json:"buy"`
	Sell     jsonLeg                  `json:"sell"`
}

func sweepToJSON(sweep []calibrate.SweepPoint) []jsonSweepPoint {
	out := make([]jsonSweepPoint, len(sweep))
	for i, s := range sweep {
		out[i] = jsonSweepPoint{C: s.C, MAE: round(s.MAE, 4), Bias: round(s.Bias, 4)}
	}
	return out
}

func round(v float64, places int) float64 {
	mult := 1.0
	for i := 0; i < places; i++ {
		mult *= 10
	}
	return float64(int64(v*mult+sign(v)*0.5)) / mult
}

func legToJSON(l calibrate.LegResult) jsonLeg {
	bounds := make([]jsonBiasBound, len(l.Bounds))
	for i, b := range l.Bounds {
		bounds[i] = jsonBiasBound{C: b.C, Low: round(b.Low, 4), High: round(b.High, 4)}
	}
	out := jsonLeg{
		Selection: l.Selection,
		N:         l.Legacy.N, NItems: l.Legacy.NItems, Spearman: round(l.Legacy.Spearman, 4),
		Sweep: sweepToJSON(l.Legacy.Sweep), NCensored: l.NCensored, Discards: l.Discards,
		Cohorts: jsonCohorts{
			CompletedWithin: l.Cohorts.CompletedWithin,
			CancelledWithin: l.Cohorts.CancelledWithin,
			CompletedAfter:  l.Cohorts.CompletedAfter,
			CancelledAfter:  l.Cohorts.CancelledAfter,
			StillOpen:       l.Cohorts.StillOpen,
		},
		Horizon: jsonHorizonCohorts{
			Exact: l.Horizon.Exact, Bounded: l.Horizon.Bounded,
			ObservationGaps:    l.Horizon.ObservationGaps,
			EarlyCancellations: l.Horizon.EarlyCancellations,
			LegacyOffers:       l.Horizon.LegacyOffers,
		},
		ExactN: l.N, BoundedN: l.Horizon.Bounded, NSelectedItems: l.NItems,
		NItemDayClusters: l.NClusters, ExactSpearman: round(l.Spearman, 4),
		ExactSweep: sweepToJSON(l.Sweep),
		BoundsN:    l.BoundsN, Bounds: bounds,
		Legacy: jsonLegacyDiagnostic{
			N: l.Legacy.N, NItems: l.Legacy.NItems, Spearman: round(l.Legacy.Spearman, 4),
			Sweep: sweepToJSON(l.Legacy.Sweep),
		},
		Warning:   "exact_horizon and bias_bounds use raw cumulative observations when available; legacy_completed_within is retained only for historical comparison",
		Strata:    strataToJSON(l.Strata),
		Estimates: estimatesToJSON(l.Estimates),
	}
	if r, ok := l.Legacy.ZeroBiasRate(); ok {
		v := round(r, 4)
		out.ZeroBias = &v
		out.Legacy.ZeroBias = &v
	}
	if ci, ok := l.Legacy.ZeroBiasCI(); ok {
		out.ZeroBiasCI = &jsonInterval{Low: round(ci.Low, 4), High: round(ci.High, 4)}
		out.Legacy.ZeroBiasCI = out.ZeroBiasCI
	}
	if r, ok := l.ZeroBiasRate(); ok {
		v := round(r, 4)
		out.ExactZeroBias = &v
	}
	if ci, ok := l.ZeroBiasCI(); ok {
		out.ExactZeroBiasCI = &jsonInterval{Low: round(ci.Low, 4), High: round(ci.High, 4)}
	}
	if interval, ok := l.ZeroBiasRateBounds(); ok {
		out.RateBounds = &jsonInterval{Low: round(interval.Low, 4), High: round(interval.High, 4)}
	}
	if l.Censored != nil {
		out.Sensitivity = &jsonSensitivity{
			N: l.Censored.N, Spearman: round(l.Censored.Spearman, 4),
			Sweep: sweepToJSON(l.Censored.Sweep),
			Note:  "linear-fill-in-time projection of terminal offers after the horizon; an assumption, not a measurement",
		}
	}
	return out
}

func newCalibrateFillCmd() *cobra.Command {
	var configPath string
	var userID, characterID string
	var horizonHours, buyHorizonHours, sellHorizonHours float64
	var startTS, endTS int64
	var selection calibrate.Selection
	var jsonOutput bool

	cmd := &cobra.Command{
		Use:   "calibrate-fill",
		Short: "Audit fill-model capture rates against real GE offers",
		Long: "calibrate-fill compares fixed-window market volume with the operator's offer history.\n" +
			"It requires complete market coverage, reconstructs exact/bounded horizon quantities\n" +
			"from raw RuneLite observations, and keeps wider bounds across gaps and legacy rows.\n" +
			"It reports the old completed-within diagnostic separately. It does not\n" +
			"update offer or market rows and does not change recommendation behavior.\n" +
			"Recommendations and Decisions are read to compare an Offer's actual price\n" +
			"with its linked accepted Decision's and to label its semantics, tier and\n" +
			"Exposure.\n" +
			"Strata report every counted Offer once per leg by origin (posted, adopted,\n" +
			"imported) and outcome (exact, bounded, early cancellation, zero eligible flow,\n" +
			"coverage gap, or a discard), with repricing, passive/marketable/unknown\n" +
			"execution evidence and production matched-lot money.\n" +
			"Estimates report censoring bounds (what the observations allow) apart from\n" +
			"sampling intervals that resample item-day and weekly clusters, counting\n" +
			"repeated polls of one Market snapshot as one Exposure. Each is labelled by\n" +
			"semantics and tier; too few clusters report the interval as unsupported.",
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	addPortfolioFlags(cmd, &userID, &characterID)
	cmd.Flags().Float64Var(&horizonHours, "horizon", 0, "Compatibility alias: set both leg windows in hours")
	cmd.Flags().Float64Var(&buyHorizonHours, "buy-horizon", 0, "Buy window in hours (default: config's horizon_hours)")
	cmd.Flags().Float64Var(&sellHorizonHours, "sell-horizon", 0, "Sell window in hours (default: config's sell_window_hours)")
	cmd.Flags().Int64Var(&startTS, "start-ts", 0, "Include Offers posted at or after this UTC Unix second")
	cmd.Flags().Int64Var(&endTS, "end-ts", 0, "Include full leg deadlines at or before this UTC Unix second")
	cmd.Flags().StringVar(&selection.Origin, "origin", "", "Offer origin (posted, adopted or imported)")
	cmd.Flags().IntVar(&selection.TierMinutes, "tier-minutes", 0, "Linked accepted Decision's round-trip tier in minutes")
	cmd.Flags().Int64Var(&selection.Semantics, "semantics", 0, "Linked accepted Decision's recommendation semantics version")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Print one JSON object instead of the report")

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		cfg, err := resolveConfig(configPath, 0, false, 0, false, nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		buyH, sellH := cfg.HorizonHours, cfg.SellWindowHours
		if cmd.Flags().Changed("horizon") {
			buyH, sellH = horizonHours, horizonHours
		}
		if cmd.Flags().Changed("buy-horizon") {
			buyH = buyHorizonHours
		}
		if cmd.Flags().Changed("sell-horizon") {
			sellH = sellHorizonHours
		}
		flags := cmd.Flags()
		if flags.Changed("start-ts") {
			selection.StartTS = &startTS
		}
		if flags.Changed("end-ts") {
			selection.EndTS = &endTS
		}
		if flags.Changed("origin") && selection.Origin == "" {
			return fmt.Errorf("--origin must be posted, adopted or imported")
		}
		if flags.Changed("tier-minutes") && selection.TierMinutes <= 0 {
			return fmt.Errorf("--tier-minutes must be positive")
		}
		if flags.Changed("semantics") && selection.Semantics <= 0 {
			return fmt.Errorf("--semantics must be positive")
		}
		if err := selection.Validate(); err != nil {
			return err
		}
		var filters *calibrate.Selection
		if selection != (calibrate.Selection{}) {
			filters = &selection
		}

		owner, err := resolvePortfolioOwner(cfg, userID, characterID)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		result, err := calibrate.Run(cfg, owner, buyH, sellH, selection)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if jsonOutput {
			printJSON(jsonCalibrateOut{
				Selection:    filters,
				HorizonHours: result.HorizonHours, BuyHorizonHours: result.BuyHorizonHours,
				SellHorizonHours: result.SellHorizonHours,
				Evidence:         result.Evidence,
				Buy:              legToJSON(result.Buy), Sell: legToJSON(result.Sell),
			})
			return nil
		}
		if filters != nil {
			fmt.Print("selection (inclusive)")
			if selection.StartTS != nil {
				fmt.Printf(" posted >= %s", time.Unix(startTS, 0).UTC().Format(time.RFC3339))
			}
			if selection.EndTS != nil {
				fmt.Printf(" deadline <= %s", time.Unix(endTS, 0).UTC().Format(time.RFC3339))
			}
			if selection.Origin != "" {
				fmt.Printf(" origin=%s", selection.Origin)
			}
			if selection.TierMinutes != 0 {
				fmt.Printf(" tier=%dm", selection.TierMinutes)
			}
			if selection.Semantics != 0 {
				fmt.Printf(" semantics=%d", selection.Semantics)
			}
			fmt.Println()
		}
		e := result.Evidence
		fmt.Printf("evidence exclusions: unresolved=%d duplicate=%d cross_device=%d clock_regression=%d unselected=%d unanchored=%d\n",
			e.Unresolved, e.Duplicate, e.CrossDevice, e.ClockRegression, e.Unselected, e.Unanchored)
		printCalibrateLeg("BUY leg", result.BuyHorizonHours, result.Buy)
		printCalibrateLeg("SELL leg", result.SellHorizonHours, result.Sell)
		return nil
	}
	return cmd
}

func printCalibrateLeg(label string, horizon float64, l calibrate.LegResult) {
	fmt.Printf("%s (%.2fh): reconstructed exact=%d bounded=%d, selected=%d (%d items, %d item-day clusters)\n",
		label, horizon, l.Horizon.Exact, l.Horizon.Bounded, l.BoundsN, l.NItems, l.NClusters)
	if c := l.Selection; c != nil {
		fmt.Printf("  selection included=%d other_origin=%d missing_posted_at=%d before_start_ts=%d window_exceeds_end_ts=%d missing_link=%d other_tier=%d other_semantics=%d\n", c.Included, c.OtherOrigin, c.MissingTime, c.BeforeStart, c.AfterEnd, c.MissingLink, c.OtherTier, c.OtherSemantics)
		if c.Included == 0 {
			fmt.Println("  empty selection")
		}
	}
	fmt.Printf("  observation_gaps=%d early_cancellations=%d legacy_offers=%d\n",
		l.Horizon.ObservationGaps, l.Horizon.EarlyCancellations, l.Horizon.LegacyOffers)
	fmt.Printf("  exact-horizon Spearman=%.3f; realized fill fraction exactly 1.0 for %.0f%% and 0.0 for %.0f%%.\n",
		l.Spearman, l.FracAtOne*100, l.FracAtZero*100)
	fmt.Printf("  %-8s %10s %10s\n", "c", "exact MAE", "exact bias")
	for _, s := range l.Sweep {
		fmt.Printf("  %-8.3f %10.4f %10.4f\n", s.C, s.MAE, s.Bias)
	}
	if r, ok := l.ZeroBiasRate(); ok {
		fmt.Printf("  exact-horizon zero-bias rate: c = %.3f", r)
		if ci, ok := l.ZeroBiasCI(); ok {
			fmt.Printf(" (item-day bootstrap 95%% CI %.3f..%.3f)", ci.Low, ci.High)
		} else {
			fmt.Printf(" (item-day sampling interval unsupported: fewer than %d clusters or failed resamples)", calibrate.MinBootstrapClusters)
		}
		fmt.Println()
	} else {
		fmt.Printf("  exact-horizon zero-bias rate: not identified in [0,1]\n")
	}
	if interval, ok := l.ZeroBiasRateBounds(); ok {
		fmt.Printf("  zero-bias capture-rate interval allowed by all realized bounds: %.3f..%.3f\n", interval.Low, interval.High)
	} else {
		fmt.Printf("  zero-bias capture-rate interval allowed by all realized bounds: not identified in [0,1]\n")
	}
	if len(l.Bounds) > 0 {
		fmt.Printf("  reconstructed eligible-offer bias bounds (n=%d; excludes early cancellations):\n", l.BoundsN)
		fmt.Printf("  %-8s %10s %10s\n", "c", "bias low", "bias high")
		for _, b := range l.Bounds {
			fmt.Printf("  %-8.3f %10.4f %10.4f\n", b.C, b.Low, b.High)
		}
	}

	printCalibrateEstimates(l.Estimates)

	fmt.Printf("  -- legacy completed-within diagnostic: n=%d (%d items), Spearman=%.3f --\n",
		l.Legacy.N, l.Legacy.NItems, l.Legacy.Spearman)
	fmt.Printf("  WARNING: legacy completed-within is selected on fast completion; it is diagnostic, not population calibration.\n")
	fmt.Printf("  cohorts: completed_within=%d cancelled_before_horizon=%d completed_after=%d cancelled_after=%d still_open=%d\n",
		l.Cohorts.CompletedWithin, l.Cohorts.CancelledWithin, l.Cohorts.CompletedAfter,
		l.Cohorts.CancelledAfter, l.Cohorts.StillOpen)
	fmt.Printf("  %-8s %10s %10s\n", "c", "legacy MAE", "legacy bias")
	for _, s := range l.Legacy.Sweep {
		fmt.Printf("  %-8.3f %10.4f %10.4f\n", s.C, s.MAE, s.Bias)
	}
	if r, ok := l.Legacy.ZeroBiasRate(); ok {
		fmt.Printf("  completed-cohort zero-bias diagnostic (exact): c = %.3f", r)
		if ci, ok := l.Legacy.ZeroBiasCI(); ok {
			fmt.Printf(" (item-day bootstrap 95%% CI %.3f..%.3f)", ci.Low, ci.High)
		}
		fmt.Println()
	} else {
		fmt.Printf("  completed-cohort zero-bias diagnostic: not identified in [0,1]\n")
	}
	if l.Censored != nil {
		fmt.Printf("  -- assumption-dependent sensitivity only: linear fill in time, n=%d, Spearman=%.3f --\n", l.Censored.N, l.Censored.Spearman)
		fmt.Printf("  %-8s %10s %10s\n", "c", "MAE", "bias")
		for _, s := range l.Censored.Sweep {
			fmt.Printf("  %-8.3f %10.4f %10.4f\n", s.C, s.MAE, s.Bias)
		}
	}
	printCalibrateStrata(l.Strata)
	if len(l.Discards) > 0 {
		fmt.Println("  discards:")
		for _, reason := range []string{
			calibrate.ReasonMissingPostedAt, calibrate.ReasonInvalidQty,
			calibrate.ReasonNoMarketData, calibrate.ReasonOutsideCoverage,
			calibrate.ReasonInsufficientCoverage, calibrate.ReasonZeroTouchedVolume,
		} {
			if n := l.Discards[reason]; n > 0 {
				fmt.Printf("    %-32s %d\n", reason, n)
			}
		}
	}
	fmt.Println()
}

// printCalibrateEstimates prints each estimate's censoring bounds apart from
// its clustered sampling intervals, labelled by every context it holds.
func printCalibrateEstimates(estimates []calibrate.Estimate) {
	if len(estimates) == 0 {
		return
	}
	fmt.Println("  -- uncertainty: censoring bounds (identification) vs clustered sampling (95%) --")
	for _, e := range estimates {
		label := "context"
		if e.Pooled {
			label = "pooled"
		}
		fmt.Printf("  %s%s offers=%d exact=%d bounded=%d exposures=%d decisions=%d unlinked=%d\n",
			label, formatContexts(e.Contexts), e.Offers, e.Exact, e.Bounded, e.Exposures, e.Decisions, e.Unlinked)
		if e.Censoring != nil {
			fmt.Printf("    censoring bounds %.3f..%.3f\n", e.Censoring.Low, e.Censoring.High)
		} else {
			fmt.Printf("    censoring bounds: not identified in [0,1]\n")
		}
		for _, b := range e.Sampling {
			fmt.Printf("    %s sampling: clusters=%d replicates=%d failed=%d no_root=%d", b.Scheme, b.Clusters, b.Replicates, b.Failed, b.NoRoot)
			if b.Unsupported != "" {
				fmt.Printf(" unsupported (%s)\n", b.Unsupported)
				continue
			}
			fmt.Printf(" low %.3f..%.3f high %.3f..%.3f\n", b.Lower.Low, b.Lower.High, b.Upper.Low, b.Upper.High)
		}
	}
}

func formatContexts(contexts []calibrate.RecommendationContext) string {
	var out string
	for _, c := range contexts {
		if c.Linked {
			out += fmt.Sprintf(" semantics=%d/tier=%dm:%d", c.Semantics, c.TierMinutes, c.Offers)
		} else {
			out += fmt.Sprintf(" unlinked:%d", c.Offers)
		}
	}
	return out
}

// printCalibrateStrata prints one block per origin/outcome row. Every counted
// Offer on the leg appears in exactly one row.
func printCalibrateStrata(strata []calibrate.Stratum) {
	if len(strata) == 0 {
		return
	}
	fmt.Println("  -- strata: every counted Offer by origin and outcome --")
	for _, s := range strata {
		fmt.Printf("  %-8s %-22s offers=%d observation_gaps=%d legacy_evidence=%d repriced=%d\n",
			s.Origin, s.Outcome, s.Offers, s.ObservationGaps, s.LegacyEvidence, s.Repriced)
		if s.Fill.N > 0 {
			fmt.Printf("    horizon fill fraction %.3f..%.3f (n=%d)\n", s.Fill.Low, s.Fill.High, s.Fill.N)
		} else {
			fmt.Printf("    horizon fill fraction: none reconstructable\n")
		}
		fmt.Printf("    execution passive=%d marketable=%d unknown=%d\n",
			s.Execution.Passive, s.Execution.Marketable, s.Execution.Unknown)
		g := s.Suggested
		fmt.Printf("    actual price mean=%.1f; suggested linked=%d unlinked=%d", g.ActualPriceMean, g.Linked, g.Unlinked)
		if g.Linked > 0 {
			fmt.Printf(" (actual %.1f vs suggested %.1f; price above=%d at=%d below=%d; qty above=%d at=%d below=%d)",
				g.LinkedActualPriceMean, g.SuggestedPriceMean, g.PriceAbove, g.PriceAt, g.PriceBelow,
				g.QtyAbove, g.QtyAt, g.QtyBelow)
		}
		fmt.Println()
		fmt.Printf("    order size min=%d median=%.1f max=%d; contexts:%s\n",
			s.OrderSize.Min, s.OrderSize.Median, s.OrderSize.Max, formatContexts(s.Contexts))
		c := s.Concentration
		fmt.Printf("    concentration items=%d days=%d item_days=%d top_item=%.0f%% top_day=%.0f%% top_item_day=%.0f%%\n",
			c.Items, c.Days, c.ItemDays, c.TopItemShare*100, c.TopDayShare*100, c.TopItemDayShare*100)
		m := s.Money
		fmt.Printf("    observed money matched_qty=%d buy_cost=%d sell_revenue_net=%d tax=%d profit=%d\n",
			m.MatchedQty, m.BuyCost, m.SellRevenueNet, m.Tax, m.Profit)
	}
}
