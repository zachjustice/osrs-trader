package main

import (
	"context"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/zachjustice/quality-flipping-algorithm/internal/backtest"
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

// backtestScheduleFlags are the controlled-clock flags. They are resolved
// together because their validity depends on each other: the decision
// times come from exactly one of the two forms, and neither form means
// anything without the cutoff.
type backtestScheduleFlags struct {
	decisionTS    string
	startTS       int64
	step          time.Duration
	count         int
	cutoffTS      int64
	explicitSet   bool
	startSet      bool
	stepSet       bool
	countSet      bool
	cutoffTSIsSet bool
}

// resolveBacktestSchedule turns the controlled-clock flags into a
// backtest.Schedule, or nil when none was given (the legacy grid). It
// checks only how the flags combine; the schedule's own shape -- ordering,
// duplicates, a non-positive step, decisions at or after the cutoff -- is
// backtest.Schedule.Resolve's to refuse, so the CLI passes values through
// rather than second-guessing them.
func resolveBacktestSchedule(f backtestScheduleFlags) (*backtest.Schedule, error) {
	generator := f.startSet || f.stepSet || f.countSet
	if !f.explicitSet && !generator {
		if f.cutoffTSIsSet {
			return nil, fmt.Errorf("--cutoff-ts needs a decision schedule: pass --decision-ts, or --decision-start-ts with --decision-step and --decision-count")
		}
		return nil, nil
	}
	if !f.cutoffTSIsSet {
		return nil, fmt.Errorf("--cutoff-ts is required with a decision schedule; it is never derived from the buy or sell window")
	}
	sched := &backtest.Schedule{CutoffTS: f.cutoffTS}
	if f.explicitSet {
		for _, raw := range strings.Split(f.decisionTS, ",") {
			ts, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
			if err != nil {
				return nil, fmt.Errorf("--decision-ts must be comma-separated epoch-second timestamps, got %q", raw)
			}
			sched.Decisions = append(sched.Decisions, ts)
		}
	}
	if generator {
		if !f.startSet || !f.stepSet || !f.countSet {
			return nil, fmt.Errorf("--decision-start-ts, --decision-step and --decision-count go together; pass all three")
		}
		if f.step%time.Second != 0 {
			return nil, fmt.Errorf("--decision-step must be a whole number of seconds, got %s", f.step)
		}
		sched.Every = &backtest.ScheduleEvery{StartTS: f.startTS, StepSeconds: int64(f.step / time.Second), Count: f.count}
	}
	return sched, nil
}

// backtestRevisitFlags are the execution-policy flags.
type backtestRevisitFlags struct {
	policy    string
	every     time.Duration
	offset    time.Duration
	everySet  bool
	offsetSet bool
}

// resolveBacktestRevisit attaches the manual revisit schedule to sched, the
// controlled clock it is declared on. zero-delay, the default, leaves sched
// alone. As with the schedule, only how the flags combine is checked here;
// a non-positive interval or a negative offset is passed through for
// backtest.Schedule.Resolve to refuse.
func resolveBacktestRevisit(f backtestRevisitFlags, sched *backtest.Schedule) error {
	switch f.policy {
	case string(backtest.RevisitZeroDelay):
		if f.everySet || f.offsetSet {
			return fmt.Errorf("--revisit-every and --revisit-offset apply only to --revisit-policy manual")
		}
		return nil
	case string(backtest.RevisitManual):
	default:
		return fmt.Errorf("--revisit-policy must be 'zero-delay' or 'manual'")
	}
	if sched == nil {
		return fmt.Errorf("--revisit-policy manual needs a decision schedule: its revisits are declared on the controlled clock (--decision-ts, or --decision-start-ts with --decision-step and --decision-count, plus --cutoff-ts)")
	}
	if !f.everySet {
		return fmt.Errorf("--revisit-policy manual requires --revisit-every; the schedule is an input, never inferred")
	}
	if f.every%time.Second != 0 || f.offset%time.Second != 0 {
		return fmt.Errorf("--revisit-every and --revisit-offset must be whole numbers of seconds")
	}
	sched.Revisit = &backtest.RevisitSchedule{
		OffsetSeconds: int64(f.offset / time.Second), EverySeconds: int64(f.every / time.Second)}
	return nil
}

// backtestLiquidationFlags declare one liquidation on the controlled clock.
type backtestLiquidationFlags struct {
	atTS      int64
	window    time.Duration
	atSet     bool
	windowSet bool
}

// resolveBacktestLiquidation attaches the declared liquidation to sched.
// Only how the flags combine is checked here; whether the time falls inside
// the replay, or on a revisit, is backtest.Schedule.Resolve's to refuse.
func resolveBacktestLiquidation(f backtestLiquidationFlags, sched *backtest.Schedule) error {
	if !f.atSet && !f.windowSet {
		return nil
	}
	if !f.atSet || !f.windowSet {
		return fmt.Errorf("--liquidate-at and --liquidate-window go together; pass both")
	}
	if sched == nil {
		return fmt.Errorf("--liquidate-at needs a decision schedule: a liquidation is an action declared on the controlled clock (--decision-ts, or --decision-start-ts with --decision-step and --decision-count, plus --cutoff-ts)")
	}
	if f.window%time.Second != 0 {
		return fmt.Errorf("--liquidate-window must be a whole number of seconds, got %s", f.window)
	}
	sched.Liquidation = &backtest.LiquidationSchedule{AtTS: f.atTS, WindowSeconds: int64(f.window / time.Second)}
	return nil
}

// resolveBacktestHoldingMark validates --holding-mark.
func resolveBacktestHoldingMark(mark string, set bool, source, itemIDs string) (backtest.HoldingMark, error) {
	switch m := backtest.HoldingMark(mark); m {
	case backtest.MarkBid, backtest.MarkAsk, backtest.MarkNone:
		if set && source != "db" && itemIDs == "" {
			return "", fmt.Errorf("--holding-mark requires --source db")
		}
		return m, nil
	}
	return "", fmt.Errorf("--holding-mark must be 'bid', 'ask' or 'none'")
}

// valuationText is a boundary valuation for the text report: the value, or
// why there is none. An absent mark prints as unknown, never as zero.
func valuationText(v backtest.Valuation) string {
	switch {
	case v.ValueGP != nil:
		return fmt.Sprintf("value=%s mark=%s:%d@%d", commaInt(*v.ValueGP), v.Mark, *v.UnitGP, v.MarkTS)
	case v.Reason != "":
		return fmt.Sprintf("value=unknown mark=%s:%s reason=%s", v.Mark, v.Status, v.Reason)
	}
	return fmt.Sprintf("value=unknown mark=%s:%s", v.Mark, v.Status)
}

// printEconomics prints the economic result contract. Sold profit is the
// only realized figure; the valuation-inclusive one says so, and a figure
// with no value prints as unavailable or unknown, never as zero.
func printEconomics(e backtest.Economics) {
	gp := func(v float64) string { return commaInt(int64(math.Round(v))) }
	header := fmt.Sprintf("Economics v%d: period %d..%d   slots: %d", e.Version, e.PeriodStartTS, e.PeriodEndTS, e.Slots)
	if e.Evidence == backtest.EvidenceBounded {
		header += "   evidence: bounded (some outcomes rest on windows the collector did not fully cover)"
	}
	fmt.Println(header)
	fmt.Printf("Sold profit (realized, after Tax): %s\n", gp(e.SoldProfitGP))
	t := e.Terminal
	if v := e.ValuationInclusiveProfitGP; v != nil {
		fmt.Printf("Valuation-inclusive profit (mark %s, NOT realized): %s = sold %s + unrealized %s on %d owned units\n",
			e.Mark, gp(*v), gp(e.SoldProfitGP), commaInt(*t.UnrealizedGP), t.Units)
	} else {
		fmt.Printf("Valuation-inclusive profit (mark %s, NOT realized): unknown, %d of %d owned units have no mark\n",
			e.Mark, t.UnvaluedUnits, t.Units)
	}
	fmt.Printf("Terminal inventory: %d units   outstanding purchase cost: %s   marked: %d units at %s   unvalued: %d units\n",
		t.Units, commaInt(t.CostGP), t.MarkedUnits, commaInt(t.MarkedValueGP), t.UnvaluedUnits)
	fmt.Printf("Occupied Slot-hours: %.2f of %.2f available   idle: %.2f   undeparted at boundary: %d Offers, %.2f Slot-hours\n",
		e.OccupiedSlotHours, e.AvailableSlotHours, e.IdleSlotHours, e.UndepartedOffers, e.UndepartedSlotHours)
	if r := e.RealizedGPPerSlotHour; r != nil {
		fmt.Printf("Realized gp/slot-hr: %s\n", gp(*r))
	} else {
		fmt.Println("Realized gp/slot-hr: unavailable (no occupied Slot-hours)")
	}
	fmt.Printf("Capital-time: %s gp-hours\n", gp(e.CapitalGPHours))
	l := e.Losses
	orNone := func(v *float64) string {
		if v == nil {
			return "none"
		}
		return gp(*v)
	}
	fmt.Printf("Losses: %d losing trades for %s   worst trade: %s   worst cycle: %s   max drawdown: %s\n",
		l.LosingTrades, gp(l.LossGP), orNone(l.WorstTradeGP), orNone(l.WorstCycleGP), gp(l.MaxDrawdownGP))
	share := func(c *backtest.ConcentrationShare) string {
		if c == nil {
			return "none"
		}
		return fmt.Sprintf("top item %d %.0f%% (HHI %.2f)", c.TopItemID, c.TopShare*100, c.HHI)
	}
	fmt.Printf("Concentration: %d items   spent: %s   Slot-hours: %s\n",
		e.Concentration.Items, share(e.Concentration.SpentGP), share(e.Concentration.SlotHours))
}

// counts renders a count map as key=value pairs in key order.
func counts(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%d", k, m[k])
	}
	return strings.Join(parts, " ")
}

// printShadowAudit prints the shadow admission audit: its summary, then one
// line per candidate per decision with its fate, cause, exact and
// approximate Tax, persistence basis and, when it priced a Quote, the
// min_profit floor's basis beside the order Evaluate sized.
func printShadowAudit(a *backtest.ShadowAudit) {
	fmt.Printf("Shadow audit: %d decisions   %d candidates   missed %d   fates: %s   causes: %s\n",
		len(a.Decisions), a.Candidates, a.Missed, counts(a.Fates), counts(a.Causes))
	fmt.Printf("Shadow population: %s\n", a.Population)
	for _, d := range a.Decisions {
		for _, c := range d.Candidates {
			line := fmt.Sprintf("shadow ts=%d item=%d fate=%s cause=%s", d.TS, c.ItemID, c.Fate, c.Cause)
			if c.Check != "" {
				line += " check=" + c.Check
			}
			if c.Rank > 0 {
				line += fmt.Sprintf(" rank=%d", c.Rank)
			}
			line += " evaluation=" + c.Evaluation
			if c.EvaluationReason != "" {
				line += " evaluation_reason=" + c.EvaluationReason
			}
			line += fmt.Sprintf(" missed=%t", c.Missed)
			if t := c.Tax; t.Rule != "" {
				line += fmt.Sprintf(" sell=%d tax_approx=%.2f tax_exact=%d tax_rule=%s", t.SellGP, t.ApproxGP, t.ExactGP, t.Rule)
			}
			line += fmt.Sprintf(" exact_rank=%d exact_admitted=%t", c.Tax.Exact.Rank, c.Tax.Exact.Admitted)
			p := c.Persistence
			line += fmt.Sprintf(" persistence=%d/%d observed of %dh (%s)", p.PassingHours, p.ObservedHours, p.WindowHours, p.Path)
			if f := c.Floors.Cycle; f != nil {
				line += fmt.Sprintf(" min_profit=%.0f on %.1f units (%s) over %gh+%gh passed=%t selected=%d units %.0f over %.2f slot-h passes_at_selected=%t",
					f.ProfitGP, f.BasisQty, f.BasisQtySource, f.BuyWindowH, f.SellWindowH, f.Passed,
					f.SelectedQty, f.SelectedProfitGP, f.SelectedSlotHours, f.PassesAtSelected)
			}
			fmt.Println(line)
		}
	}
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
	var decisions bool
	var shadowAudit bool
	var itemIDs string
	var admissionAudit string
	var ranked bool
	var schedFlags backtestScheduleFlags
	var revisitFlags backtestRevisitFlags
	var liquidationFlags backtestLiquidationFlags
	var conservation bool
	var holdingMark string
	var personalPath string

	cmd := &cobra.Command{
		Use:   "backtest",
		Short: "Replay historical data with the shared scoring model",
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().Int64Var(&gold, "gold", 0, "Available gold (overrides config)")
	cmd.Flags().IntVar(&topN, "top-n", 75, "Maximum candidate items to replay")
	cmd.Flags().StringVar(&source, "source", "api", "Data source: 'api' (shallow calibration against TODAY's selected panel, ~2wk 1h) or 'db' (causal historical replay, 5m)")
	cmd.Flags().StringVar(&universe, "universe", "top-volume", "DB universe: 'top-volume' (per-cycle causal volume rank) or 'prefilter' (per-cycle causal historical admission)")
	cmd.Flags().Int64Var(&endTS, "end-ts", 0, "Pin the replay to data at or before this epoch-second timestamp")
	cmd.Flags().Int64Var(&startTS, "start-ts", 0, "Report decisions at or after this epoch-second timestamp (history before it is lookback only)")
	cmd.Flags().Int64Var(&lastDecisionTS, "last-decision-ts", 0, "Do not start a cycle after this epoch-second timestamp (default: as late as the data allows)")
	cmd.Flags().StringVar(&schedFlags.decisionTS, "decision-ts", "", "Controlled clock: comma-separated, ascending epoch-second decision timestamps (needs --cutoff-ts)")
	cmd.Flags().Int64Var(&schedFlags.startTS, "decision-start-ts", 0, "Controlled clock: first decision timestamp of a start/step/count schedule")
	cmd.Flags().DurationVar(&schedFlags.step, "decision-step", 0, "Controlled clock: spacing of a start/step/count schedule, e.g. 1h")
	cmd.Flags().IntVar(&schedFlags.count, "decision-count", 0, "Controlled clock: number of decisions in a start/step/count schedule")
	cmd.Flags().Int64Var(&schedFlags.cutoffTS, "cutoff-ts", 0, "Controlled clock: terminal accounting cutoff; outcomes after it are not read or counted")
	cmd.Flags().StringVar(&revisitFlags.policy, "revisit-policy", string(backtest.RevisitZeroDelay), "Execution: 'zero-delay' (sensitivity case: every Offer acted on at its own event) or 'manual' (collect, cancel, place sells only at declared revisits; needs a decision schedule)")
	cmd.Flags().DurationVar(&revisitFlags.every, "revisit-every", 0, "Manual revisits: interval between revisits, e.g. 2h")
	cmd.Flags().DurationVar(&revisitFlags.offset, "revisit-offset", 0, "Manual revisits: first revisit this long after the first decision (default 0)")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Print one JSON replay report")
	cmd.Flags().BoolVar(&trace, "trace", false, "Print a per-cycle trace line for every chosen candidate")
	cmd.Flags().BoolVar(&decisions, "decisions", false, "Export every decision's admission, evaluation, allocation and outcome rows (--source db)")
	cmd.Flags().BoolVar(&shadowAudit, "shadow-audit", false, "Audit admission losses (--source db --universe prefilter): evaluate every mapping item with admission history at every decision, attribute each one's fate to one cause, and report exact beside approximate Tax and each profit floor's basis; loads every candidate's series")
	cmd.Flags().BoolVar(&conservation, "conservation", false, "Export the gold, unit, Tax and slot reconciliation after every decision and at the boundary (--source db)")
	cmd.Flags().StringVar(&holdingMark, "holding-mark", string(backtest.MarkBid), "Boundary valuation of owned units: 'bid' or 'ask' (last observed since the buying decision, less Tax) or 'none'; it changes equity only")
	cmd.Flags().Int64Var(&liquidationFlags.atTS, "liquidate-at", 0, "Controlled clock: offer every Holding for sale at its last bid at this epoch-second timestamp (a revisit, under manual revisits)")
	cmd.Flags().DurationVar(&liquidationFlags.window, "liquidate-window", 0, "Controlled clock: how long a liquidation's sell Offers work, e.g. 2h")
	cmd.Flags().StringVar(&personalPath, "personal-context", "", "Initial Personal context (--source db): a JSON file of gold, slots, active_offers, holdings and recent_buys the replay starts from, in place of the configured gold and Slots")
	expFlags := addExperimentFlags(cmd, "relative-touch", "wide-grid")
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
		exp, err := expFlags.resolve()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		schedFlags.explicitSet = cmd.Flags().Changed("decision-ts")
		schedFlags.startSet = cmd.Flags().Changed("decision-start-ts")
		schedFlags.stepSet = cmd.Flags().Changed("decision-step")
		schedFlags.countSet = cmd.Flags().Changed("decision-count")
		schedFlags.cutoffTSIsSet = cmd.Flags().Changed("cutoff-ts")
		schedule, err := resolveBacktestSchedule(schedFlags)
		if err == nil {
			revisitFlags.everySet = cmd.Flags().Changed("revisit-every")
			revisitFlags.offsetSet = cmd.Flags().Changed("revisit-offset")
			err = resolveBacktestRevisit(revisitFlags, schedule)
		}
		if err == nil {
			liquidationFlags.atSet = cmd.Flags().Changed("liquidate-at")
			liquidationFlags.windowSet = cmd.Flags().Changed("liquidate-window")
			err = resolveBacktestLiquidation(liquidationFlags, schedule)
		}
		var mark backtest.HoldingMark
		if err == nil {
			mark, err = resolveBacktestHoldingMark(holdingMark, cmd.Flags().Changed("holding-mark"), source, itemIDs)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if decisions && source != "db" && itemIDs == "" {
			fmt.Fprintln(os.Stderr, "--decisions requires --source db")
			os.Exit(1)
		}
		if shadowAudit && universeMode != backtest.UniversePrefilter {
			fmt.Fprintln(os.Stderr, "--shadow-audit requires --source db --universe prefilter")
			os.Exit(1)
		}
		if conservation && source != "db" && itemIDs == "" {
			fmt.Fprintln(os.Stderr, "--conservation requires --source db")
			os.Exit(1)
		}
		var personal *backtest.PersonalContext
		if personalPath != "" {
			if source != "db" && itemIDs == "" {
				fmt.Fprintln(os.Stderr, "--personal-context requires --source db")
				os.Exit(1)
			}
			raw, readErr := os.ReadFile(personalPath)
			if readErr == nil {
				personal, readErr = backtest.ParsePersonalContext(raw)
			}
			if readErr != nil {
				fmt.Fprintf(os.Stderr, "--personal-context: %v\n", readErr)
				os.Exit(1)
			}
		}
		if cmd.Flags().Changed("start-ts") && source == "api" && !exp.IsControl() {
			return fmt.Errorf("--start-ts is not supported with an experiment for --source api")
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
			Source:             src,
			Universe:           universeMode,
			TopN:               topN,
			ItemIDs:            ids,
			AdmissionAuditIDs:  auditIDs,
			StartTS:            startTSPtr,
			EndTS:              endTSPtr,
			LastDecisionTS:     lastDecisionTSPtr,
			Schedule:           schedule,
			Trace:              trace,
			ExportDecisions:    decisions,
			ShadowAudit:        shadowAudit,
			ExportConservation: conservation,
			HoldingMark:        mark,
			Experiment:         exp,
			Personal:           personal,
			RankByScore:        true,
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

		if !exp.IsControl() {
			fmt.Printf("Experiment: %s\n", exp)
		}
		if trace {
			// cycle= is still the RECOMMENDATION time. Under the persistent
			// portfolio a trade no longer resolves inside that cycle, so the
			// line also carries when its sell offer actually got a slot
			// (sell_placed=0 means it never did), when the trade ended
			// (terminal=0 means it was still live at the replay boundary),
			// how many units a liquidation sold, how many are held or still
			// in an Offer and therefore NOT in pnl, the status that names
			// which of those happened, and when each Offer left its slot.
			for _, tl := range res.Trace {
				fmt.Printf("trace cycle=%d item=%d:%s buy=%d sell=%d bought=%d sold=%d pnl=%.0f net=%.0f flow=%.1f score=%.0f sell_placed=%d terminal=%d liquidated=%d held=%d unresolved=%d status=%s buy_departed=%d sell_departed=%d\n",
					tl.CycleTS, tl.ItemID, tl.ItemName, tl.Buy, tl.Sell, tl.Bought, tl.Sold, tl.PnL,
					tl.NetUnit, tl.FullFlow, tl.Score,
					tl.SellPlacedTS, tl.TerminalTS, tl.Liquidated, tl.Held, tl.Unresolved, tl.Status,
					tl.BuyDepartedTS, tl.SellDepartedTS)
			}
		}
		// The clock comes first: a legacy-grid report must not be read as a
		// controlled comparison, and a controlled one carries the identity
		// every arm of that comparison has to share.
		if c := res.Clock; c.Mode == backtest.ClockSchedule {
			fmt.Printf("Clock: schedule   decisions: %d (%d..%d)   cutoff: %d   SHA-256: %s\n",
				len(c.Decisions), c.Decisions[0], c.Decisions[len(c.Decisions)-1], c.CutoffTS, c.SHA256)
		} else {
			fmt.Printf("Clock: %s   step: %gh (the buy window); not a controlled comparison\n", c.Mode, res.StepHours)
		}
		if rv := res.Revisit; rv.Schedule != nil {
			fmt.Printf("Revisits: %s   every: %s   offset: %s   revisits: %d (%d..%d)   actions: %s\n",
				rv.Mode, time.Duration(rv.Schedule.EverySeconds)*time.Second, time.Duration(rv.Schedule.OffsetSeconds)*time.Second,
				rv.Schedule.Count, rv.Schedule.FirstTS, rv.Schedule.LastTS, strings.Join(rv.Actions, ", "))
		} else {
			fmt.Printf("Revisits: %s (sensitivity case: every Offer is collected, cancelled and followed by its sell at its own event instant)\n", rv.Mode)
		}
		if p := res.Personal; p != nil {
			fmt.Printf("Personal context: gold %s   free slots: %d   active offers: %d   holdings: %d   recent buys: %d\n",
				commaInt(p.Gold), p.Slots, len(p.ActiveOffers), len(p.Holdings), len(p.RecentBuys))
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

		fmt.Printf("Cycles: %d   GP/cycle: %s   GP/hour: %s\n", res.Cycles, commaInt(int64(res.GPPerCycle)), commaInt(int64(res.GPPerHour)))
		fmt.Printf("Profitable cycles: %.0f%%   Total: %s   Max drawdown: %s\n",
			res.ProfitableFrac*100, commaInt(int64(res.Total)), commaInt(int64(res.MaxDrawdown)))
		printEconomics(res.Economics)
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
		// Total counts sold units only. Part of the capital may still be on
		// the board or held, so whenever it is the boundary is printed with
		// every Offer and Holding and its valuation, and a reader is never
		// handed a bare Total that quietly excludes owned inventory
		// (ADR-0010).
		if l := res.Liquidation; l != nil {
			fmt.Printf("Liquidation: at %d   window: %s   price: %s\n",
				l.AtTS, time.Duration(l.WindowSeconds)*time.Second, l.Price)
			for _, lr := range res.Liquidations {
				fmt.Printf("liquidation item=%d:%s cycle=%d units=%d price=%d tax=%d sold=%d gross=%s tax_paid=%s pnl=%s status=%s\n",
					lr.ItemID, lr.ItemName, lr.CycleTS, lr.Units, lr.PriceGP, lr.UnitTaxGP, lr.Sold,
					commaInt(lr.GrossGP), commaInt(lr.TaxGP), fmtGP(lr.PnL), lr.Status)
			}
		}
		if b := res.Boundary; b != nil {
			fmt.Printf("At boundary ts=%d: open buys %d, open sells %d, reserved %s, unsold inventory %d units at cost %s (NOT scored), free cash %s\n",
				b.TS, b.OpenBuys, b.OpenSells, commaInt(b.ReservedGP),
				b.InventoryUnits, commaInt(b.InventoryCostGP), commaInt(b.FreeCashGP))
			if b.TerminalOffers > 0 || b.UncollectedGP > 0 {
				fmt.Printf("Awaiting collection at boundary: %d ended Offers still holding slots, %s gp uncollected (NOT in free cash)\n",
					b.TerminalOffers, commaInt(b.UncollectedGP))
			}
			for _, o := range b.Offers {
				line := fmt.Sprintf("boundary offer item=%d:%s side=%s state=%s cycle=%d placed=%d filled=%d/%d units=%d",
					o.ItemID, o.ItemName, o.Side, o.State, o.CycleTS, o.PlacedTS, o.Filled, o.Qty, o.Units)
				if o.Liquidation {
					line += " liquidation"
				}
				if w := o.Window; w != nil {
					line += fmt.Sprintf(" window=%s collected=%d/%d item_rows=%d", w.Coverage, w.Collected, w.Expected, w.ItemRows)
				}
				if o.Valuation != nil {
					line += " " + valuationText(*o.Valuation)
				}
				fmt.Println(line)
			}
			for _, h := range b.Holdings {
				fmt.Printf("boundary holding item=%d:%s cycle=%d since=%d units=%d cost=%s %s\n",
					h.ItemID, h.ItemName, h.CycleTS, h.SinceTS, h.Units, commaInt(h.CostGP), valuationText(h.Valuation))
			}
			e := b.Equity
			if e.EquityGP != nil {
				fmt.Printf("Equity (valuation-inclusive, mark %s, NOT realized): %s = %s gold + %s for %d marked units\n",
					e.Mark, commaInt(*e.EquityGP), commaInt(e.CashGP), commaInt(e.InventoryValueGP), e.MarkedUnits)
			} else {
				fmt.Printf("Equity (valuation-inclusive, mark %s): unknown, %d units have no mark; %s gold + %s for %d marked units\n",
					e.Mark, e.UnvaluedUnits, commaInt(e.CashGP), commaInt(e.InventoryValueGP), e.MarkedUnits)
			}
		}
		for _, c := range res.Conservation {
			fmt.Printf("conservation ts=%d kind=%s spendable=%d reserved=%d uncollected_proceeds=%d uncollected_refunds=%d spent=%d sold_gross=%d tax=%d bought=%d sold=%d held=%d in_active_offers=%d awaiting_collection=%d holdings_cost=%d slots=%d+%d/%d\n",
				c.TS, c.Kind, c.SpendableGP, c.ReservedGP, c.UncollectedProceedsGP, c.UncollectedRefundsGP,
				c.SpentGP, c.SoldGrossGP, c.TaxGP, c.UnitsBought, c.UnitsSold, c.UnitsHeld,
				c.UnitsInActiveOffers, c.UnitsAwaitingCollection, c.HoldingsCostGP,
				c.SlotsActive, c.SlotsAwaitingCollection, c.Slots)
		}
		// A DB replay never drops a selected Offer for want of data, so the
		// report says how many outcomes rest on incomplete collection, and
		// what the cache can and cannot tell about the missing timestamps.
		if o := res.Outcomes; o != nil {
			fmt.Printf("Outcome evidence: %d selected   complete %d (no-fill %d)   bounded by missing collection %d (unknown %d)\n",
				o.Selected, o.Complete, o.NoFill, o.Bounded, o.Unknown)
			if o.Bounded > 0 {
				fmt.Printf("Coverage: %s\n", o.Basis)
			}
		}
		for _, d := range res.Decisions {
			fmt.Printf("decision ts=%d epoch=%d admitted=%d allocated=%d items=%d\n",
				d.TS, d.Epoch, d.Admitted, d.Allocated, len(d.Items))
			for _, row := range d.Items {
				line := fmt.Sprintf("decision ts=%d item=%d admission=%s", d.TS, row.ItemID, row.Admission)
				if row.AdmissionReason != "" {
					line += " reason=" + row.AdmissionReason
				}
				if row.Rank > 0 {
					line += fmt.Sprintf(" rank=%d", row.Rank)
				}
				if row.Evaluation != "" {
					line += " evaluation=" + row.Evaluation
				}
				if row.EvaluationReason != "" {
					line += " evaluation_reason=" + row.EvaluationReason
				}
				if row.Allocation != "" {
					line += " allocation=" + row.Allocation
				}
				if row.AllocationReason != "" {
					line += " allocation_reason=" + row.AllocationReason
				}
				if len(row.CapacityReasons) > 0 {
					line += " capacity_reasons=" + strings.Join(row.CapacityReasons, ",")
				}
				if p := row.Plan; p != nil {
					line += fmt.Sprintf(" pick=%d", p.Pick)
					if p.Alternative > 0 {
						line += fmt.Sprintf(" alternative=%d", p.Alternative)
					}
					line += fmt.Sprintf(" qty=%d/%d e_profit=%.1f slot_hours=%.3f score=%.1f",
						p.Qty, p.FullQty, p.EProfit, p.SlotHours, p.Score)
				}
				if o := row.Outcome; o != nil {
					line += fmt.Sprintf(" status=%s evidence=%s bought=%d/%d buy_window_collected=%d/%d",
						o.Status, o.Evidence, o.Bought, o.Qty, o.BuyWindow.Collected, o.BuyWindow.Expected)
				}
				fmt.Println(line)
			}
		}
		if a := res.ShadowAudit; a != nil {
			printShadowAudit(a)
		}
		fmt.Printf("Max window ts reached: %d\n", res.MaxWindowTS)
		if len(res.Items) > 0 {
			fmt.Println("Top items by realized P&L")
			for i, item := range res.Items {
				if i == 20 {
					break
				}
				fmt.Printf("  %d:%s selections=%d ordered=%d bought=%d sold=%d liquidated=%d pnl=%s\n", item.ItemID, item.ItemName, item.Selections, item.Ordered, item.Bought, item.Sold, item.Liquidated, fmtGP(item.PnL))
			}
		}
		fmt.Println(res.Note)
		return nil
	}
	cmd.AddCommand(newBacktestCompareCmd())

	return cmd
}
