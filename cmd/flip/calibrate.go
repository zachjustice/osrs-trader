package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/zachjustice/osrs-trader/internal/calibrate"
)

// jsonSweepPoint/jsonLeg/jsonCalibrateOut are the --json contract for
// `calibrate-fill`, modeled on grade.go's json* types one leg deeper (this
// command reports two legs, grade.go reports one calibration table).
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

type jsonLeg struct {
	N           int              `json:"n"`
	NItems      int              `json:"n_items"`
	Spearman    float64          `json:"spearman"`
	Sweep       []jsonSweepPoint `json:"sweep"`
	NCensored   int              `json:"n_censored"`
	Discards    map[string]int   `json:"discards"`
	Sensitivity *jsonSensitivity `json:"censored_linear_proxy_sensitivity,omitempty"`
}

type jsonCalibrateOut struct {
	HorizonHours float64 `json:"horizon_hours"`
	Buy          jsonLeg `json:"buy"`
	Sell         jsonLeg `json:"sell"`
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
	out := jsonLeg{
		N: l.N, NItems: l.NItems, Spearman: round(l.Spearman, 4),
		Sweep: sweepToJSON(l.Sweep), NCensored: l.NCensored, Discards: l.Discards,
	}
	if l.Censored != nil {
		out.Sensitivity = &jsonSensitivity{
			N: l.Censored.N, Spearman: round(l.Censored.Spearman, 4),
			Sweep: sweepToJSON(l.Censored.Sweep),
			Note:  "linear-fill-in-time projection of the censored tail; an assumption, not a measurement -- see internal/calibrate's CensoredSensitivity doc comment",
		}
	}
	return out
}

func newCalibrateFillCmd() *cobra.Command {
	var configPath string
	var horizonHours float64
	var endTS int64
	var jsonOutput bool

	cmd := &cobra.Command{
		Use:   "calibrate-fill",
		Short: "Check the fill model's capture rate against real GE offers (read-only)",
		Long: "calibrate-fill replays every ge_offers row against a fixed [posted, posted+horizon]\n" +
			"window of market.db volume and compares predicted capture (c*V/qty_total) to the\n" +
			"realized fill fraction (qty_filled/qty_total), swept over a range of candidate\n" +
			"capture rates c, separately for the buy and sell leg. It never writes to\n" +
			"market.db or journal.db. See internal/calibrate's package doc comment for why\n" +
			"this exists and what makes its comparison valid.",
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().Float64Var(&horizonHours, "horizon", 0, "Fixed window width in hours (default: config's horizon_hours)")
	cmd.Flags().Int64Var(&endTS, "end-ts", 0, "Bound the analysis to offers whose window ends at or before this unix-second timestamp (default: unbounded)")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Print one JSON object instead of the report")

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		cfg, err := resolveConfig(configPath, 0, false, 0, false, nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		h := horizonHours
		if !cmd.Flags().Changed("horizon") {
			h = cfg.HorizonHours
		}
		var endTSPtr *int64
		if cmd.Flags().Changed("end-ts") {
			endTSPtr = &endTS
		}

		result, err := calibrate.Run(cfg, h, endTSPtr)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		if jsonOutput {
			printJSON(jsonCalibrateOut{
				HorizonHours: result.HorizonHours,
				Buy:          legToJSON(result.Buy),
				Sell:         legToJSON(result.Sell),
			})
			return nil
		}

		printCalibrateLeg("BUY leg", result.Buy)
		printCalibrateLeg("SELL leg", result.Sell)
		return nil
	}

	return cmd
}

func printCalibrateLeg(label string, l calibrate.LegResult) {
	biasSeenPositive := false
	fmt.Printf("%s: n=%d (%d items), Spearman(V/qty_total, real)=%.3f\n", label, l.N, l.NItems, l.Spearman)
	fmt.Printf("  Spearman is one number for the whole sweep -- it's invariant to the\n")
	fmt.Printf("  monotone c-rescaling below except where the min(1,...) clamp bites; MAE\n")
	fmt.Printf("  and bias are what actually move with c.\n")
	fmt.Printf("  realized fill fraction is exactly 1.0 for %.0f%% of these and 0.0 for %.0f%%.\n",
		l.FracAtOne*100, l.FracAtZero*100)
	fmt.Printf("  With that much mass at 1.0 and pred clamped at min(1,...), over-predicting\n")
	fmt.Printf("  is free on the completed majority, so MAE is minimised by a rate that\n")
	fmt.Printf("  over-predicts. PICK THE ZERO-BIAS CROSSING, not the MAE minimum.\n")
	fmt.Printf("  %-8s %10s %10s\n", "c", "MAE", "bias")
	for _, s := range l.Sweep {
		marker := ""
		if s.Bias >= 0 && !biasSeenPositive {
			marker = "  <- bias crosses zero here"
			biasSeenPositive = true
		}
		fmt.Printf("  %-8.2f %10.4f %10.4f%s\n", s.C, s.MAE, s.Bias, marker)
	}
	if r, ok := l.ZeroBiasRate(); ok {
		fmt.Printf("  zero-bias rate (interpolated): c = %.3f   <- THE ANSWER\n", r)
	} else {
		fmt.Printf("  zero-bias rate: NOT BRACKETED by the sweep -- widen CandidateRates\n")
	}
	fmt.Printf("  censored (offer lifetime > window, excluded from headline): %d\n", l.NCensored)
	if l.Censored != nil {
		fmt.Printf("  -- sensitivity check only, linear-fill-in-time projection, n=%d, Spearman=%.3f --\n", l.Censored.N, l.Censored.Spearman)
		fmt.Printf("  %-8s %10s %10s\n", "c", "MAE", "bias")
		for _, s := range l.Censored.Sweep {
			fmt.Printf("  %-8.2f %10.4f %10.4f\n", s.C, s.MAE, s.Bias)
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
			if n, ok := l.Discards[reason]; ok && n > 0 {
				fmt.Printf("    %-32s %d\n", reason, n)
			}
		}
	}
	fmt.Println()
}
