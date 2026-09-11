package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/zachjustice/osrs-trader/internal/backtest"
)

func resolveBacktestUniverse(source, universe string, universeFlagSet bool, itemIDs, admissionAudit string) (backtest.UniverseMode, error) {
	var mode backtest.UniverseMode
	switch universe {
	case "top-volume":
		mode = backtest.UniverseTopVolume
	case "prefilter":
		mode = backtest.UniversePrefilter
	default:
		return 0, fmt.Errorf("--universe must be 'top-volume' or 'prefilter'")
	}
	if universeFlagSet && source != "db" {
		return 0, fmt.Errorf("--universe is supported only with --source db")
	}
	if mode == backtest.UniversePrefilter && source != "db" {
		return 0, fmt.Errorf("--universe prefilter requires --source db")
	}
	if mode == backtest.UniversePrefilter && itemIDs != "" {
		return 0, fmt.Errorf("--universe prefilter cannot be combined with --item-ids")
	}
	if admissionAudit != "" && (source != "db" || mode != backtest.UniversePrefilter) {
		return 0, fmt.Errorf("--admission-audit requires --source db --universe prefilter")
	}
	return mode, nil
}

// validateBacktestTopN rejects a non-positive --top-n at the CLI edge,
// before config loading, DB opening, or any network access. The two
// sources disagree about what an invalid value means -- internal/backtest
// slices universe[:topN], which panics for a negative bound, while SQLite
// reads LIMIT -1 as "no limit" -- so neither backend may see one. The
// check is unconditional even though an explicit --item-ids run supplies
// its own universe and never consults topN: making a flag's validity
// depend on another flag is a worse contract than refusing a value the
// operator plainly did not mean.
func validateBacktestTopN(topN int) error {
	if topN <= 0 {
		return fmt.Errorf("--top-n must be greater than zero")
	}
	return nil
}

func newBacktestCmd() *cobra.Command {
	var configPath string
	var horizon int
	var gold int64
	var topN int
	var source string
	var universe string
	var endTS int64
	var startTS int64
	var lastDecisionTS int64
	var jsonOutput bool
	var trace bool
	var relativeTouch bool
	var wideGrid bool
	var itemIDs string
	var admissionAudit string
	var ranked bool

	cmd := &cobra.Command{
		Use:   "backtest",
		Short: "Replay historical data, scored the same way `flip run` scores",
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().Int64Var(&gold, "gold", 0, "Available gold (overrides config)")
	cmd.Flags().IntVar(&topN, "top-n", 75, "Maximum candidate items to replay")
	cmd.Flags().StringVar(&source, "source", "api", "Data source: 'api' (shallow calibration against TODAY's selected panel, ~2wk 1h) or 'db' (causal historical replay, 5m)")
	cmd.Flags().StringVar(&universe, "universe", "top-volume", "DB universe: 'top-volume' (per-cycle causal volume rank) or 'prefilter' (per-cycle causal historical admission)")
	cmd.Flags().Int64Var(&endTS, "end-ts", 0, "Pin the replay to data at or before this epoch-second timestamp")
	cmd.Flags().Int64Var(&startTS, "start-ts", 0, "Report decisions at or after this epoch-second timestamp (history before it is lookback only)")
	cmd.Flags().Int64Var(&lastDecisionTS, "last-decision-ts", 0, "Do not start a cycle after this epoch-second timestamp (default: as late as the data allows)")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Print one JSON replay report")
	cmd.Flags().BoolVar(&trace, "trace", false, "Print a per-cycle trace line for every chosen candidate")
	cmd.Flags().BoolVar(&relativeTouch, "relative-touch", false, "Experiment: re-centre buy-touch probability on each historical spot price")
	cmd.Flags().BoolVar(&wideGrid, "wide-grid", false, "Experiment: price each item over the wide spread-anchored grid (QGrid unioned with spread-anchored plans), not QGrid alone. Mutually exclusive with --relative-touch: they are separate seams into evaluate, and combining them is an error.")
	cmd.Flags().StringVar(&itemIDs, "item-ids", "", "Experiment: comma-separated DB item IDs to replay instead of the volume-selected universe")
	cmd.Flags().StringVar(&admissionAudit, "admission-audit", "", "Experiment: comma-separated item IDs to audit at every historical admission epoch")
	cmd.Flags().BoolVar(&ranked, "ranked", false, "Deprecated compatibility flag; score-ranked allocation is always enabled")
	addHorizonFlag(cmd, &horizon)

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if source != "api" && source != "db" {
			fmt.Println("--source must be 'api' or 'db'.")
			os.Exit(1)
		}
		if err := validateBacktestTopN(topN); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		universeMode, universeErr := resolveBacktestUniverse(
			source, universe, cmd.Flags().Changed("universe"), itemIDs, admissionAudit)
		if universeErr != nil {
			fmt.Fprintln(os.Stderr, universeErr)
			os.Exit(1)
		}
		if relativeTouch && wideGrid {
			// --relative-touch and --wide-grid are two independent experiment
			// seams into evaluate (EvaluateRelativeTouch / EvaluateWideGrid).
			// Nothing composes them, so pick one rather than silently
			// preferring one over the other.
			fmt.Fprintln(os.Stderr, "--relative-touch and --wide-grid are separate experiments; pass at most one.")
			os.Exit(1)
		}
		if cmd.Flags().Changed("start-ts") && source == "api" && (relativeTouch || wideGrid) {
			return fmt.Errorf("--start-ts is not supported with --relative-touch or --wide-grid for --source api")
		}
		cfg, err := resolveConfig(configPath, gold, cmd.Flags().Changed("gold"), 0, false, nil)
		if err == nil {
			cfg, err = resolveTier(cfg, horizon)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		var endTSPtr *int64
		if cmd.Flags().Changed("end-ts") {
			endTSPtr = &endTS
		}
		var startTSPtr *int64
		if cmd.Flags().Changed("start-ts") {
			startTSPtr = &startTS
		}
		// Left nil, the last cycle start is DERIVED from horizon +
		// sell_window, so two horizons are never scored over the same period.
		// Passing it pins the decision grid's right edge; an arm whose data
		// cannot cover it refuses (InsufficientDataError, printed below at
		// exit 0) rather than silently reporting a shorter period.
		var lastDecisionTSPtr *int64
		if cmd.Flags().Changed("last-decision-ts") {
			lastDecisionTSPtr = &lastDecisionTS
		}

		src := backtest.SourceAPI
		if source == "db" {
			src = backtest.SourceDB
		}
		var ids []int64
		if itemIDs != "" {
			for _, raw := range strings.Split(itemIDs, ",") {
				id, parseErr := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
				if parseErr != nil || id <= 0 {
					fmt.Fprintln(os.Stderr, "--item-ids must contain positive comma-separated integer IDs")
					os.Exit(1)
				}
				ids = append(ids, id)
			}
		}
		var auditIDs []int64
		if admissionAudit != "" {
			for _, raw := range strings.Split(admissionAudit, ",") {
				id, parseErr := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
				if parseErr != nil || id <= 0 {
					fmt.Fprintln(os.Stderr, "--admission-audit must contain positive comma-separated integer IDs")
					os.Exit(1)
				}
				auditIDs = append(auditIDs, id)
			}
		}

		// RankByScore is unconditionally true, and --ranked is a deprecated
		// no-op flag: score-ranked allocation is always enabled, which is what
		// every reachable path through the old dispatch ladder already did.
		// A non-empty ids forces the DB replay whatever --source says -- an
		// explicit item universe is a DB concept (see backtest.Options.ItemIDs).
		res, err := backtest.Run(context.Background(), cfg, backtest.Options{
			Source:            src,
			Universe:          universeMode,
			TopN:              topN,
			ItemIDs:           ids,
			AdmissionAuditIDs: auditIDs,
			StartTS:           startTSPtr,
			EndTS:             endTSPtr,
			LastDecisionTS:    lastDecisionTSPtr,
			Trace:             trace,
			RelativeTouch:     relativeTouch,
			WideGrid:          wideGrid,
			RankByScore:       true,
		})
		if err != nil {
			if ide, ok := err.(*backtest.InsufficientDataError); ok {
				fmt.Println(ide.Error())
				return nil
			}
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if jsonOutput {
			printJSON(res)
			return nil
		}

		if trace {
			// cycle= is still the RECOMMENDATION time. Under the persistent
			// portfolio a trade no longer resolves inside that cycle, so the
			// line also carries when its sell offer actually got a slot
			// (sell_placed=0 means it never did), when the trade ended
			// (terminal=0 means it was still live at the replay boundary),
			// how many units were dumped at a covered terminal bid, how many
			// are unresolved and therefore NOT in pnl, and the status that
			// names which of those happened.
			for _, tl := range res.Trace {
				fmt.Printf("trace cycle=%d item=%d:%s buy=%d sell=%d bought=%d sold=%d pnl=%.0f net=%.0f flow=%.1f score=%.0f sell_placed=%d terminal=%d marked=%d unresolved=%d status=%s\n",
					tl.CycleTS, tl.ItemID, tl.ItemName, tl.Buy, tl.Sell, tl.Bought, tl.Sold, tl.PnL,
					tl.NetUnit, tl.FullFlow, tl.Score,
					tl.SellPlacedTS, tl.TerminalTS, tl.MarkedOut, tl.Unresolved, tl.Status)
			}
		}
		if res.Admission != nil {
			// The admission line already reports the universe hash: for a
			// prefilter replay Result.UniverseSHA256 IS Admission.SHA256.
			fmt.Printf("Admission epochs: %d..%d (%d)   Items/epoch: %d..%d   Union: %d   SHA-256: %s\n",
				res.Admission.FirstEpoch, res.Admission.LastEpoch, res.Admission.Epochs,
				res.Admission.MinItems, res.Admission.MaxItems, res.UniverseSize, res.Admission.SHA256)
		} else if res.UniverseSHA256 != nil {
			fmt.Printf("Universe: union %d items   SHA-256: %s\n", res.UniverseSize, *res.UniverseSHA256)
		}
		for _, row := range res.AdmissionAudit {
			fmt.Printf("admission epoch=%d item=%d structural=%q history=%d path=%s passing=%d/%d edge_flow=%.0f pre_max_rank=%d max_admitted=%t top_n_rank=%d admitted=%t\n",
				row.Epoch, row.ItemID, row.StructuralReason, row.HistoryHours, row.PrefilterPath,
				row.PassingHours, row.Denominator, row.EdgeFlow, row.PreMaxRank, row.MaxAdmitted,
				row.TopNRank, row.Admitted)
		}

		fmt.Printf("Cycles: %d   GP/cycle: %s   GP/hour: %s   gp/slot-hr: %s\n", res.Cycles, commaInt(int64(res.GPPerCycle)), commaInt(int64(res.GPPerHour)), commaInt(int64(res.GPPerSlotH)))
		fmt.Printf("Profitable cycles: %.0f%%   Total: %s   Max drawdown: %s\n",
			res.ProfitableFrac*100, commaInt(int64(res.Total)), commaInt(int64(res.MaxDrawdown)))
		if res.HasBuyTouch {
			extra := ""
			if res.HasBuyFrac {
				extra = fmt.Sprintf("   (mean qty filled: %.0f%%)", res.MeanBuyFrac*100)
			}
			fmt.Printf("Buy touch:  predicted %.0f%%  realized %.0f%%%s\n", res.PredBuyTouch*100, res.RealBuyTouch*100, extra)
		}
		if res.HasSellTouch {
			extra := ""
			if res.HasSellFrac {
				extra = fmt.Sprintf("   (mean qty sold: %.0f%%)", res.MeanSellFrac*100)
			}
			fmt.Printf("Sell touch: predicted %.0f%%  realized %.0f%% given buy%s\n", res.PredSellTouch*100, res.RealSellTouch*100, extra)
		}
		// Total is not the whole story once offers persist across cycles:
		// part of it was never sold at the quote, and part of the capital
		// may still be on the board. Both are printed whenever they exist,
		// so a reader is never handed a bare Total that quietly excludes
		// inventory the replay never disposed of (ADR-0010).
		if res.MarkedOutUnits > 0 {
			fmt.Printf("Marked out: %d units for %s (unrealized, already inside Total)\n",
				res.MarkedOutUnits, fmtGP(res.MarkedOutPnL))
		}
		if b := res.Boundary; b != nil {
			fmt.Printf("At boundary ts=%d: open buys %d, open sells %d, reserved %s, unsold inventory %d units at cost %s (NOT scored), free cash %s\n",
				b.TS, b.OpenBuys, b.OpenSells, commaInt(b.ReservedGP),
				b.InventoryUnits, commaInt(b.InventoryCostGP), commaInt(b.FreeCashGP))
		}
		fmt.Printf("Max window ts reached: %d\n", res.MaxWindowTS)
		if len(res.Items) > 0 {
			fmt.Println("Top items by realized P&L")
			for i, item := range res.Items {
				if i == 20 {
					break
				}
				fmt.Printf("  %d:%s selections=%d ordered=%d bought=%d sold=%d pnl=%s\n", item.ItemID, item.ItemName, item.Selections, item.Ordered, item.Bought, item.Sold, fmtGP(item.PnL))
			}
		}
		fmt.Println(res.Note)
		return nil
	}

	return cmd
}
