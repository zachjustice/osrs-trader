package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/zachjustice/osrs-trader/internal/backtest"
)

func newBacktestCompareCmd() *cobra.Command {
	var configPath string
	var manifestPath string
	var jsonOutput bool

	cmd := &cobra.Command{
		Use:   "compare",
		Short: "Compare a paired control and variant from a pinned manifest",
		Long: "Replay a manifest's control and variant on the same decisions, cutoff, resources and execution " +
			"assumptions, and report their paired differences from aggregate totals. The manifest is a JSON " +
			"file; the report's \"manifest\" is it pinned, and feeding that back reruns the comparison only on " +
			"the same code, data, mapping and Tax rules.",
		Args: cobra.NoArgs,
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().StringVar(&manifestPath, "manifest", "", "Comparison manifest (JSON); required")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Print one JSON comparison, its pinned manifest included")

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if manifestPath == "" {
			fmt.Fprintln(os.Stderr, "--manifest is required")
			os.Exit(1)
		}
		raw, err := os.ReadFile(manifestPath)
		var m *backtest.Manifest
		if err == nil {
			m, err = backtest.ParseManifest(raw)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "--manifest: %v\n", err)
			os.Exit(1)
		}
		cfg, err := resolveConfigOnly(configPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		c, err := backtest.Compare(context.Background(), cfg, *m)
		if err != nil {
			var ide *backtest.InsufficientDataError
			if errors.As(err, &ide) {
				fmt.Println(ide.Error())
				return nil
			}
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if jsonOutput {
			printJSON(c)
			return nil
		}
		printComparison(c)
		return nil
	}
	return cmd
}

// printComparison prints a paired comparison: what it is pinned to, then
// each replay's arms and their difference per scenario. Every difference is
// an absolute one, from aggregate totals; no percentage is printed.
func printComparison(c *backtest.Comparison) {
	m := c.Manifest
	p := m.Pins
	fmt.Printf("Comparison v%d (manifest v%d, economics v%d)   seed: %d   treatment: %s   control: %s   variant: %s\n",
		c.Version, m.ManifestVersion, p.Contracts.Economics, m.Seed, m.Treatment, m.Control.Name, m.Variant.Name)
	d := m.Clock.Decisions
	fmt.Printf("Clock: %d decisions (%d..%d)   cutoff: %d   SHA-256: %s\n", len(d), d[0], d[len(d)-1], m.Clock.CutoffTS, m.Clock.SHA256)
	e := m.Execution
	revisit := string(e.Revisit.Policy)
	if e.Revisit.Policy == backtest.RevisitManual {
		revisit = fmt.Sprintf("manual every %s offset %s", time.Duration(e.Revisit.EverySeconds)*time.Second,
			time.Duration(e.Revisit.OffsetSeconds)*time.Second)
	}
	fmt.Printf("Execution: revisits %s   holding mark: %s   replay fill rate: %g (independent of the prediction queue shares, buy %g sell %g)\n",
		revisit, e.HoldingMark, e.ReplayFillRate, p.Prediction.BuyQueueShare, p.Prediction.SellQueueShare)
	if l := e.Liquidation; l != nil {
		fmt.Printf("Liquidation: at %d   window: %s\n", l.AtTS, time.Duration(l.WindowSeconds)*time.Second)
	}
	in := p.Input
	fmt.Printf("Input: market.db through the cutoff, %d rows %d..%d, %d of %d five-minute timestamps collected   SHA-256: %s\n",
		in.Rows, *in.FirstTS, *in.LastTS, in.Windows, in.ExpectedWindows, in.SHA256)
	fmt.Printf("Pinned: code %s   schema %s   mapping %d items %s   Tax rules %s\n",
		p.CodeVersion, p.SchemaSHA256, p.Mapping.Items, p.Mapping.SHA256, p.TaxRules.SHA256)
	for _, a := range []backtest.ManifestArm{m.Control, m.Variant} {
		exp := "control"
		if a.Profile.Experiment != nil {
			exp = a.Experiment
		}
		fmt.Printf("Arm %s: horizon %dm (buy %gh, sell %gh)   experiment: %s\n",
			a.Name, a.HorizonMinutes, a.Profile.BuyWindowHours, a.Profile.SellWindowHours, exp)
	}
	fmt.Printf("Paired differences: %s\n", c.Basis)

	gp := func(v float64) string { return commaInt(int64(math.Round(v))) }
	signed := func(v float64) string {
		if math.Round(v) > 0 {
			return "+" + gp(v)
		}
		return gp(v)
	}
	orUnavailable := func(v *float64, f func(float64) string, why string) string {
		if v == nil {
			return why
		}
		return f(*v)
	}
	for _, rc := range c.Replays {
		fmt.Printf("Replay %s (%s)\n", rc.Replay, rc.Role)
		for _, sc := range rc.Scenarios {
			label := sc.Name
			if sc.Stress {
				label += " (stress)"
			}
			pc := sc.Personal
			fmt.Printf("  Scenario %s: gold %s   free slots: %d   active offers: %d   holdings: %d   recent buys: %d\n",
				label, commaInt(pc.Gold), pc.Slots, len(pc.ActiveOffers), len(pc.Holdings), len(pc.RecentBuys))
			for _, a := range []backtest.ArmOutcome{sc.Control, sc.Variant} {
				x := a.Economics
				fmt.Printf("    %s: admission %s (%d items)   sold profit %s   valuation-inclusive %s   occupied Slot-hours %.2f of %.2f   realized gp/slot-hr %s\n",
					a.Name, a.AdmissionSHA256, a.UniverseSize, gp(x.SoldProfitGP),
					orUnavailable(x.ValuationInclusiveProfitGP, gp, "unknown"), x.OccupiedSlotHours, x.AvailableSlotHours,
					orUnavailable(x.RealizedGPPerSlotHour, gp, "unavailable"))
			}
			df := sc.Difference
			fmt.Printf("    difference: sold profit %s   valuation-inclusive %s   occupied Slot-hours %+.2f   realized gp/slot-hr %s   capital-time %s gp-hours   outstanding cost %s   losses %s   max drawdown %s\n",
				signed(df.SoldProfitGP), orUnavailable(df.ValuationInclusiveProfitGP, signed, "unknown"),
				df.OccupiedSlotHours, orUnavailable(df.RealizedGPPerSlotHour, signed, "unavailable"),
				signed(df.CapitalGPHours), signed(float64(df.OutstandingCostGP)), signed(df.LossGP), signed(df.MaxDrawdownGP))
		}
	}
	if c.StressNote != "" {
		fmt.Printf("Stress scenarios: %s\n", c.StressNote)
	}
}
