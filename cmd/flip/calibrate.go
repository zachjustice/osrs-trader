package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/zachjustice/osrs-trader/internal/calibrate"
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

type jsonLeg struct {
	N           int              `json:"n"`
	NItems      int              `json:"n_items"`
	Spearman    float64          `json:"spearman"`
	Sweep       []jsonSweepPoint `json:"sweep"`
	NCensored   int              `json:"n_censored"`
	Discards    map[string]int   `json:"discards"`
	Cohorts     jsonCohorts      `json:"cohorts"`
	BoundsN     int              `json:"bias_bounds_n"`
	Bounds      []jsonBiasBound  `json:"bias_bounds"`
	ZeroBias    *float64         `json:"completed_cohort_zero_bias_rate,omitempty"`
	ZeroBiasCI  *jsonInterval    `json:"completed_cohort_zero_bias_ci,omitempty"`
	Warning     string           `json:"warning"`
	Sensitivity *jsonSensitivity `json:"censored_linear_proxy_sensitivity,omitempty"`
}

type jsonCalibrateOut struct {
	// HorizonHours is retained as the buy-horizon compatibility alias.
	HorizonHours     float64 `json:"horizon_hours"`
	BuyHorizonHours  float64 `json:"buy_horizon_hours"`
	SellHorizonHours float64 `json:"sell_horizon_hours"`
	Buy              jsonLeg `json:"buy"`
	Sell             jsonLeg `json:"sell"`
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
		N: l.N, NItems: l.NItems, Spearman: round(l.Spearman, 4),
		Sweep: sweepToJSON(l.Sweep), NCensored: l.NCensored, Discards: l.Discards,
		Cohorts: jsonCohorts{
			CompletedWithin: l.Cohorts.CompletedWithin,
			CancelledWithin: l.Cohorts.CancelledWithin,
			CompletedAfter:  l.Cohorts.CompletedAfter,
			CancelledAfter:  l.Cohorts.CancelledAfter,
			StillOpen:       l.Cohorts.StillOpen,
		},
		BoundsN: l.BoundsN, Bounds: bounds,
		Warning: "completed_within_window is a completion-selected diagnostic cohort, not population calibration; bias_bounds carry the assumption-free censored uncertainty",
	}
	if r, ok := l.ZeroBiasRate(); ok {
		v := round(r, 4)
		out.ZeroBias = &v
	}
	if ci, ok := l.ZeroBiasCI(); ok {
		out.ZeroBiasCI = &jsonInterval{Low: round(ci.Low, 4), High: round(ci.High, 4)}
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
	var horizonHours, buyHorizonHours, sellHorizonHours float64
	var endTS int64
	var jsonOutput bool

	cmd := &cobra.Command{
		Use:   "calibrate-fill",
		Short: "Audit fill-model capture rates against real GE offers",
		Long: "calibrate-fill compares fixed-window market volume with the operator's offer history.\n" +
			"It requires complete 5-minute coverage, separates completion/cancellation/censoring\n" +
			"cohorts, and reports assumption-free bounds for long-lived offers. It does not\n" +
			"update offer or market rows and does not change recommendation behavior.",
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().Float64Var(&horizonHours, "horizon", 0, "Compatibility alias: set both leg windows in hours")
	cmd.Flags().Float64Var(&buyHorizonHours, "buy-horizon", 0, "Buy window in hours (default: config's horizon_hours)")
	cmd.Flags().Float64Var(&sellHorizonHours, "sell-horizon", 0, "Sell window in hours (default: config's sell_window_hours)")
	cmd.Flags().Int64Var(&endTS, "end-ts", 0, "Bound analysis to offers whose window ends at or before this unix-second timestamp")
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
		var endTSPtr *int64
		if cmd.Flags().Changed("end-ts") {
			endTSPtr = &endTS
		}

		result, err := calibrate.Run(cfg, buyH, sellH, endTSPtr)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if jsonOutput {
			printJSON(jsonCalibrateOut{
				HorizonHours: result.HorizonHours, BuyHorizonHours: result.BuyHorizonHours,
				SellHorizonHours: result.SellHorizonHours,
				Buy:              legToJSON(result.Buy), Sell: legToJSON(result.Sell),
			})
			return nil
		}
		printCalibrateLeg("BUY leg", result.BuyHorizonHours, result.Buy)
		printCalibrateLeg("SELL leg", result.SellHorizonHours, result.Sell)
		return nil
	}
	return cmd
}

func printCalibrateLeg(label string, horizon float64, l calibrate.LegResult) {
	fmt.Printf("%s (%.2fh): completed-within diagnostic n=%d (%d items), Spearman=%.3f\n", label, horizon, l.N, l.NItems, l.Spearman)
	fmt.Printf("  cohorts: completed_within=%d cancelled_before_horizon=%d completed_after=%d cancelled_after=%d still_open=%d\n",
		l.Cohorts.CompletedWithin, l.Cohorts.CancelledWithin, l.Cohorts.CompletedAfter,
		l.Cohorts.CancelledAfter, l.Cohorts.StillOpen)
	fmt.Printf("  WARNING: completed-within is selected on fast completion; it is diagnostic, not population calibration.\n")
	fmt.Printf("  realized fill fraction is exactly 1.0 for %.0f%% and 0.0 for %.0f%% of this cohort.\n",
		l.FracAtOne*100, l.FracAtZero*100)
	fmt.Printf("  %-8s %10s %10s\n", "c", "MAE", "bias")
	for _, s := range l.Sweep {
		fmt.Printf("  %-8.3f %10.4f %10.4f\n", s.C, s.MAE, s.Bias)
	}
	if r, ok := l.ZeroBiasRate(); ok {
		fmt.Printf("  completed-cohort zero-bias diagnostic (exact): c = %.3f", r)
		if ci, ok := l.ZeroBiasCI(); ok {
			fmt.Printf(" (item-day bootstrap 95%% CI %.3f..%.3f)", ci.Low, ci.High)
		}
		fmt.Println()
	} else {
		fmt.Printf("  completed-cohort zero-bias diagnostic: not identified in [0,1]\n")
	}
	if len(l.Bounds) > 0 {
		fmt.Printf("  assumption-free eligible-offer bias bounds (n=%d; excludes early cancellations):\n", l.BoundsN)
		fmt.Printf("  %-8s %10s %10s\n", "c", "bias low", "bias high")
		for _, b := range l.Bounds {
			fmt.Printf("  %-8.3f %10.4f %10.4f\n", b.C, b.Low, b.High)
		}
	}
	if l.Censored != nil {
		fmt.Printf("  -- assumption-dependent sensitivity only: linear fill in time, n=%d, Spearman=%.3f --\n", l.Censored.N, l.Censored.Spearman)
		fmt.Printf("  %-8s %10s %10s\n", "c", "MAE", "bias")
		for _, s := range l.Censored.Sweep {
			fmt.Printf("  %-8.3f %10.4f %10.4f\n", s.C, s.MAE, s.Bias)
		}
	}
	if len(l.Discards) > 0 {
		fmt.Println("  discards:")
		for _, reason := range []string{
			calibrate.ReasonMissingPostedAt, calibrate.ReasonInvalidQty,
			calibrate.ReasonNoMarketData, calibrate.ReasonOutsideCoverage,
			calibrate.ReasonInsufficientCoverage, calibrate.ReasonZeroTouchedVolume,
			calibrate.ReasonAfterEndTS,
		} {
			if n := l.Discards[reason]; n > 0 {
				fmt.Printf("    %-32s %d\n", reason, n)
			}
		}
	}
	fmt.Println()
}
