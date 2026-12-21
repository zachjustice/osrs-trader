package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/zachjustice/quality-flipping-algorithm/internal/backtest"
)

func newBacktestCompareCmd() *cobra.Command {
	var configPath string
	var manifestPath string
	var jsonOutput bool
	var exportDir string
	var checkpointDir string
	var reuseDir string

	cmd := &cobra.Command{
		Use:   "compare",
		Short: "Compare a paired control and variant from a pinned manifest",
		Long: "Replay a manifest's control and variant on the same decisions, cutoff, resources and execution " +
			"assumptions, and report their paired differences from aggregate totals. The manifest is a JSON " +
			"file; the report's \"manifest\" is it pinned, and feeding that back reruns the comparison only on " +
			"the same code, data, mapping and Tax rules. A \"temporal\" declaration adds train, development and " +
			"held-out blocks, each replayed as its own pair under an embargo, with a paired block-bootstrap " +
			"interval per role, or insufficient evidence when there are too few blocks. --export-dir writes the " +
			"pinned manifest, the comparison and, per replay and arm, the declared scenario's result, " +
			"conservation trace and decision export. --reuse-dir shares verified arm replays across comparisons, " +
			"so a control another comparison already replayed under identical inputs is not replayed again.",
		Args: cobra.NoArgs,
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().StringVar(&manifestPath, "manifest", "", "Comparison manifest (JSON); required")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Print one JSON comparison, its pinned manifest included")
	cmd.Flags().StringVar(&exportDir, "export-dir", "", "Also write manifest.json, comparison.json and <replay>/<control|variant>/{result,conservation,decisions}.json here (must be missing or empty)")

	cmd.Flags().StringVar(&checkpointDir, "checkpoint-dir", "", "Save completed arm replays here and resume with the same manifest, inputs, binary and export mode")
	cmd.Flags().StringVar(&reuseDir, "reuse-dir", "", "Share arm replays here across comparisons, reusing one only when every effective input matches")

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
		if exportDir != "" {
			if err := requireEmptyExportDir(exportDir); err != nil {
				fmt.Fprintf(os.Stderr, "--export-dir: %v\n", err)
				os.Exit(1)
			}
		}
		cfg, err := resolveConfigOnly(configPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		var c *backtest.Comparison
		var exports []backtest.ArmExport
		if checkpointDir != "" || reuseDir != "" {
			dirs := []struct{ flag, path string }{{"--reuse-dir", reuseDir}, {"--checkpoint-dir", checkpointDir}, {"--export-dir", exportDir}}
			for i, a := range dirs {
				for _, b := range dirs[i+1:] {
					if a.path == "" || b.path == "" {
						continue
					}
					if err := requireSeparateCompareDirs(a.flag, a.path, b.flag, b.path); err != nil {
						fmt.Fprintln(os.Stderr, err)
						os.Exit(1)
					}
				}
			}
			c, exports, err = backtest.CompareDurable(cmd.Context(), cfg, *m, exportDir != "",
				backtest.DurableStorage{CheckpointDir: checkpointDir, ReuseDir: reuseDir, Progress: os.Stderr})
		} else if exportDir == "" {
			c, err = backtest.Compare(context.Background(), cfg, *m)
		} else {
			c, exports, err = backtest.CompareExporting(context.Background(), cfg, *m)
		}
		if err != nil {
			var ide *backtest.InsufficientDataError
			if errors.As(err, &ide) {
				fmt.Println(ide.Error())
				return nil
			}
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if exportDir != "" {
			writeExports := writeComparisonExports
			if checkpointDir != "" {
				writeExports = publishComparisonExports
			}
			if err := writeExports(exportDir, c, exports); err != nil {
				fmt.Fprintf(os.Stderr, "--export-dir: %v\n", err)
				os.Exit(1)
			}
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

// Resolve existing symlinks, including parents of a destination that
// has not been created yet.
func canonicalComparePath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if errors.Is(err, fs.ErrNotExist) {
		parent, err := canonicalComparePath(filepath.Dir(abs))
		if err != nil {
			return "", err
		}
		return filepath.Join(parent, filepath.Base(abs)), nil
	}
	return resolved, err
}

// requireSeparateCompareDirs refuses two durable directories that are the
// same or nested, and creates the first.
func requireSeparateCompareDirs(firstFlag, first, secondFlag, second string) error {
	paths := []string{first, second}
	for i, path := range paths {
		var err error
		paths[i], err = canonicalComparePath(path)
		if err != nil {
			return err
		}
	}
	overlap := fmt.Errorf("%s and %s must be separate directories", firstFlag, secondFlag)
	for i, path := range paths {
		rel, err := filepath.Rel(path, paths[1-i])
		if err != nil {
			return err
		}
		if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
			return overlap
		}
	}
	// Creating the first directory lets us also check identities on
	// case-insensitive filesystems, even when neither path existed yet.
	if err := os.MkdirAll(paths[0], 0o700); err != nil {
		return err
	}
	for i, path := range paths {
		info, err := os.Stat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for ancestor := paths[1-i]; ; ancestor = filepath.Dir(ancestor) {
			other, err := os.Stat(ancestor)
			if err == nil && os.SameFile(info, other) {
				return overlap
			}
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			if ancestor == filepath.Dir(ancestor) {
				break
			}
		}
	}
	return nil
}

// requireEmptyExportDir refuses an export directory that already has entries,
// so stale files from an earlier comparison never sit next to the new
// manifest as evidence for a different one. A missing directory is fine.
func requireEmptyExportDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("%s is not empty; use a new or empty directory", dir)
	}
	return nil
}

// publishComparisonExports stages a complete export beside its destination
// so an interrupted checkpointed comparison can publish again on resume.
func publishComparisonExports(dir string, c *backtest.Comparison, exports []backtest.ArmExport) error {
	dir, err := canonicalComparePath(dir)
	if err != nil {
		return err
	}
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(parent, ".compare-export-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err := writeComparisonExports(stage, c, exports); err != nil {
		return err
	}
	if err := requireEmptyExportDir(dir); err != nil {
		return err
	}
	// Unix rename can atomically replace an empty directory. os.Rename
	// refuses even an empty directory destination on Unix. The kernel
	// refuses to replace a directory that gained entries in the meantime.
	if err := syscall.Rename(stage, dir); err != nil {
		return &os.LinkError{Op: "rename", Old: stage, New: dir, Err: err}
	}
	return nil
}

// writeComparisonExports writes a comparison's pinned manifest and result,
// and each arm's replay split into its conservation trace, its decision
// export and the rest of its result, under <replay>/<control|variant>/ so
// a declared arm name never becomes a path.
func writeComparisonExports(dir string, c *backtest.Comparison, exports []backtest.ArmExport) error {
	write := func(path string, v any) error {
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		return os.WriteFile(path, append(b, '\n'), 0o644)
	}
	if err := write(filepath.Join(dir, "manifest.json"), c.Manifest); err != nil {
		return err
	}
	if err := write(filepath.Join(dir, "comparison.json"), c); err != nil {
		return err
	}
	for _, e := range exports {
		arm := filepath.Join(dir, string(e.Replay), e.Role)
		rest := *e.Result
		rest.Conservation, rest.Decisions = nil, nil
		for name, v := range map[string]any{
			"conservation.json": e.Result.Conservation,
			"decisions.json":    e.Result.Decisions,
			"result.json":       rest,
		} {
			if err := write(filepath.Join(arm, name), v); err != nil {
				return err
			}
		}
	}
	return nil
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
	if c.Temporal != nil {
		printTemporal(c.Temporal, signed, gp)
	}
}

// printTemporal prints the temporal analysis: the protocol and embargo,
// then per replay each block's pair and each validation role's pooled
// difference with its sampling interval, concentration sensitivity and
// censoring, each on its own line.
func printTemporal(t *backtest.TemporalComparison, signed, gp func(float64) string) {
	dur := func(s int64) string { return (time.Duration(s) * time.Second).String() }
	rate := func(v *float64) string {
		if v == nil {
			return "unavailable"
		}
		return signed(*v)
	}
	fmt.Printf("Temporal blocks: state protocol %s (%s)\n", t.StateProtocol, t.ProtocolNote)
	spans := make([]string, len(t.LabelSpans))
	for i, s := range t.LabelSpans {
		spans[i] = fmt.Sprintf("%s %s = buy %s + sell %s + revisit lags %s", s.Arm, dur(s.Seconds),
			dur(s.BuyWindowSeconds), dur(s.SellWindowSeconds), dur(s.RevisitLagsSeconds))
	}
	fmt.Printf("Embargo: %s at the end of every block (label spans: %s)\n", dur(t.EmbargoSeconds), strings.Join(spans, "; "))
	fmt.Printf("Sampling: %s; an interval needs at least %d blocks\n", t.Method, t.MinBlocks)
	fmt.Printf("Separation: %s\n", t.Separation)
	for _, tr := range t.Replays {
		fmt.Printf("Temporal replay %s (%s)\n", tr.Replay, tr.Role)
		for _, b := range tr.Blocks {
			head := fmt.Sprintf("  Block %s (%s) %d..%d: %d decisions, %d embargoed", b.Name, b.Role, b.StartTS, b.EndTS,
				len(b.Decisions), len(b.Embargoed))
			if b.Difference == nil {
				fmt.Printf("%s   no counted decision, not replayed\n", head)
				continue
			}
			d := b.Difference
			fmt.Printf("%s   difference: sold profit %s   occupied Slot-hours %+.2f   realized gp/slot-hr %s\n",
				head, signed(d.SoldProfitGP), d.OccupiedSlotHours, rate(d.RealizedGPPerSlotHour))
		}
		for _, s := range tr.Summaries {
			fmt.Printf("  Role %s: %d blocks (%s)\n", s.Role, len(s.Blocks), strings.Join(s.Blocks, ", "))
			for _, a := range []struct {
				name string
				t    backtest.PooledTotals
			}{{"control", s.Control}, {"variant", s.Variant}} {
				r := "unavailable"
				if a.t.RealizedGPPerSlotHour != nil {
					r = gp(*a.t.RealizedGPPerSlotHour)
				}
				fmt.Printf("    %s: sold profit %s   occupied Slot-hours %.2f   realized gp/slot-hr %s\n",
					a.name, gp(a.t.SoldProfitGP), a.t.OccupiedSlotHours, r)
			}
			d := s.Difference
			fmt.Printf("    pooled difference: sold profit %s   occupied Slot-hours %+.2f   capital-time %s gp-hours   realized gp/slot-hr %s\n",
				signed(d.SoldProfitGP), d.OccupiedSlotHours, signed(d.CapitalGPHours), rate(d.RealizedGPPerSlotHour))
			sm := s.Sampling
			if sm.Insufficient != "" {
				fmt.Printf("    sampling: insufficient evidence, no interval: %s\n", sm.Insufficient)
			} else {
				interval := func(iv *backtest.Interval, why string) string {
					if iv == nil {
						return "unavailable (" + why + ")"
					}
					return fmt.Sprintf("[%s, %s]", signed(iv.Lower), signed(iv.Upper))
				}
				fmt.Printf("    sampling: confidence %g over %d blocks, %d resamples, seed %d: sold profit %s   realized gp/slot-hr %s\n",
					sm.Confidence, sm.Blocks, sm.Iterations, sm.Seed, interval(sm.SoldProfitGP, ""),
					interval(sm.RealizedGPPerSlotHour, sm.RateUnavailable))
			}
			if k := s.Concentration; k.Without == nil {
				fmt.Printf("    concentration: unavailable: %s\n", k.Unavailable)
			} else {
				fmt.Printf("    concentration: top item %s (%d) moved sold profit %s, share %.2f; without it: sold profit %s   realized gp/slot-hr %s\n",
					k.TopItemName, k.TopItemID, signed(k.ContributionGP), k.Share, signed(k.Without.SoldProfitGP), rate(k.Without.RealizedGPPerSlotHour))
			}
			cen := func(c backtest.ArmCensoring) string {
				return fmt.Sprintf("%d bounded blocks, %d bounded and %d unknown outcomes, %d undeparted Offers, %d unvalued units",
					c.BoundedBlocks, c.BoundedOutcomes, c.UnknownOutcomes, c.UndepartedOffers, c.UnvaluedUnits)
			}
			fmt.Printf("    censoring: control %s; variant %s\n", cen(s.Censoring.Control), cen(s.Censoring.Variant))
		}
	}
}
