package panel

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"strings"

	"github.com/zachjustice/quality-flipping-algorithm/internal/backtest"
	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
)

// Portfolio economics -- gp/slot-hr, sold profit, GP per cycle, drawdown and
// every arm-versus-control difference in them -- come from the canonical DB
// replay (backtest.Run) and its result contract, and from nowhere else in
// this package.
//
// The panel used to run its own deployment: it reset gold and Slots at every
// tick, sold from the first buy touch, skipped an order the remaining budget
// could not cover instead of allocating, drew its population from journaled
// Suggestions and charged slot time from first touches. Each of those is a
// different meaning of "what the arm would have earned" from the replay's,
// which carries resources across decisions, revisits Offers, keeps unsold
// units as Holdings, allocates through production's policy on a causal
// population and charges Slot-hours through Departure. Two meanings of one
// number cannot both be right, so the panel now asks the replay.
//
// An arm is therefore an evaluate.Experiment: the replay can run only what
// evaluate can express. A ranking rule the registry cannot name -- a filter
// on the panel's candidates, a scoring delta -- has no Portfolio economics
// here; its evidence is the conditional item diagnostics (diagnostics.go).

// Portfolio clock defaults for the drivers. They are assumptions, not
// estimates: Result.Clock and Result.Revisit report them on every replay.
const (
	// PortfolioDecisionStepS is how often an operator returns to place new
	// Offers.
	PortfolioDecisionStepS int64 = 3600
	// PortfolioRevisitEveryS is how often an operator collects, cancels and
	// places sells between decisions.
	PortfolioRevisitEveryS int64 = 15 * 60
	// PortfolioTopN is the replay's per-epoch volume cut, `flip backtest`'s
	// default.
	PortfolioTopN = 75
)

// PortfolioComparison is everything the arms of one comparison share: the
// controlled clock with its revisit policy, the initial Personal context,
// the replay's causal population and the boundary valuation. Only the
// experiment differs between arms.
type PortfolioComparison struct {
	// Clock is the controlled decision clock; its Revisit, when set, is the
	// manual revisit policy.
	Clock backtest.Schedule
	// Personal is the initial Personal context; nil starts from the
	// configured gold and Slots.
	Personal *backtest.PersonalContext
	// Universe and TopN select the replay's population.
	Universe backtest.UniverseMode
	TopN     int
	// HoldingMark values owned units at the boundary.
	HoldingMark backtest.HoldingMark
}

// Options is the canonical replay request for one arm.
func (c PortfolioComparison) Options(exp evaluate.Experiment) backtest.Options {
	clock := c.Clock
	return backtest.Options{
		Source: backtest.SourceDB, Universe: c.Universe, TopN: c.TopN,
		Schedule: &clock, Personal: c.Personal, HoldingMark: c.HoldingMark,
		Experiment: exp, RankByScore: true,
	}
}

// Run replays exp under the comparison.
func (c PortfolioComparison) Run(ctx context.Context, cfg *config.Config, exp evaluate.Experiment) (PortfolioResult, error) {
	res, err := backtest.Run(ctx, cfg, c.Options(exp))
	if err != nil {
		return PortfolioResult{}, fmt.Errorf("panel: replay %s: %w", exp, err)
	}
	return PortfolioResult{Arm: exp.String(), Replay: res, Config: *cfg}, nil
}

// WindowClock is the controlled clock over one evaluation window: a decision
// every stepS from the first multiple of stepS at or after startTS through
// endTS, manual revisits every revisitS from the first decision, and a
// cutoff outcomeSpanS after the last decision. Callers comparing arms with
// different windows pass the widest arm's span, so every arm gets the same
// time to resolve its Offers.
func WindowClock(startTS, endTS, stepS, revisitS, outcomeSpanS int64) (backtest.Schedule, error) {
	if stepS <= 0 {
		return backtest.Schedule{}, fmt.Errorf("panel: decision step must be positive, got %ds", stepS)
	}
	first := (startTS + stepS - 1) / stepS * stepS
	if first > endTS {
		return backtest.Schedule{}, fmt.Errorf("panel: window %d..%d holds no %ds decision", startTS, endTS, stepS)
	}
	count := int((endTS-first)/stepS) + 1
	last := first + int64(count-1)*stepS
	return backtest.Schedule{
		Every:    &backtest.ScheduleEvery{StartTS: first, StepSeconds: stepS, Count: count},
		CutoffTS: last + outcomeSpanS,
		Revisit:  &backtest.RevisitSchedule{EverySeconds: revisitS},
	}, nil
}

// PortfolioResult is one arm's Portfolio economics: the canonical replay's
// Result, unchanged. Every Portfolio figure the panel reports is read from
// it, never recomputed.
type PortfolioResult struct {
	Arm    string
	Replay *backtest.Result
	// Config is the configuration the replay ran with. The replay result
	// does not record it, yet starting gold, slots and windows all come from
	// it, so Diff compares it.
	Config config.Config
}

// PortfolioDiff is an arm's difference from the control, each term a
// difference of two replay results' own figures.
type PortfolioDiff struct {
	// GPPerSlotHour is the difference in realized gp/slot-hr, nil when
	// either replay's rate is unavailable; GPPerSlotHourPct is it as a
	// percentage of the control's, NaN then. Report both (PctDelta).
	GPPerSlotHour    *float64
	GPPerSlotHourPct float64
	SoldProfitGP     float64
	GPPerCycle       float64
	MaxDrawdownGP    float64
}

// Diff is arm minus ctl. It refuses two replays that did not share a clock,
// revisit policy, Personal context, population, valuation and economics
// version: their difference would mix the experiment with the assumptions.
func Diff(arm, ctl PortfolioResult) (PortfolioDiff, error) {
	a, c := arm.Replay, ctl.Replay
	for _, check := range []struct {
		what     string
		got, ctl any
	}{
		{"clock", a.Clock.SHA256, c.Clock.SHA256},
		{"revisit policy", a.Revisit, c.Revisit},
		{"personal context", a.Personal, c.Personal},
		{"config", arm.Config, ctl.Config},
		{"universe", a.UniverseSHA256, c.UniverseSHA256},
		{"liquidation", a.Liquidation, c.Liquidation},
		{"holding mark", a.Economics.Mark, c.Economics.Mark},
		{"economics version", a.Economics.Version, c.Economics.Version},
	} {
		if !reflect.DeepEqual(check.got, check.ctl) {
			return PortfolioDiff{}, fmt.Errorf("panel: arm %s and control %s do not share a %s", arm.Arm, ctl.Arm, check.what)
		}
	}
	if a.Clock.Mode != backtest.ClockSchedule {
		return PortfolioDiff{}, fmt.Errorf("panel: arm %s did not run on the controlled clock", arm.Arm)
	}
	d := PortfolioDiff{
		GPPerSlotHourPct: math.NaN(),
		SoldProfitGP:     a.Economics.SoldProfitGP - c.Economics.SoldProfitGP,
		GPPerCycle:       a.GPPerCycle - c.GPPerCycle,
		MaxDrawdownGP:    a.Economics.Losses.MaxDrawdownGP - c.Economics.Losses.MaxDrawdownGP,
	}
	if ar, cr := a.Economics.RealizedGPPerSlotHour, c.Economics.RealizedGPPerSlotHour; ar != nil && cr != nil {
		v := *ar - *cr
		d.GPPerSlotHour = &v
		d.GPPerSlotHourPct = PctDelta(*ar, *cr)
	}
	return d, nil
}

// RenderPortfolio is the Portfolio economics table for a control and its
// arms, every figure read off the replay results: a header naming the
// shared clock, revisit policy, Personal context and population, then one
// row per arm with its difference from the control.
func RenderPortfolio(ctl PortfolioResult, arms ...PortfolioResult) (string, error) {
	var out strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&out, format+"\n", args...) }
	r := ctl.Replay
	w("Portfolio economics v%d (canonical DB replay; realized figures count sold units only)", r.Economics.Version)
	w("  clock %s: %d decisions, cutoff %d, sha256 %s", r.Clock.Mode, len(r.Clock.Decisions), r.Clock.CutoffTS, r.Clock.SHA256)
	if rv := r.Revisit; rv.Schedule != nil {
		w("  revisits %s every %ds from %d (%d)", rv.Mode, rv.Schedule.EverySeconds, rv.Schedule.FirstTS, rv.Schedule.Count)
	} else {
		w("  revisits %s (sensitivity case)", rv.Mode)
	}
	if p := r.Personal; p != nil {
		w("  personal context: gold %d, free slots %d, active offers %d, holdings %d, recent buys %d",
			p.Gold, p.Slots, len(p.ActiveOffers), len(p.Holdings), len(p.RecentBuys))
	}
	universe := "stated items"
	if r.UniverseSHA256 != nil {
		universe = *r.UniverseSHA256
	}
	w("  universe: %d items, sha256 %s; holdings marked %s", r.UniverseSize, universe, r.Economics.Mark)
	w("  %-44s %11s %11s %9s %12s %12s %11s %11s %9s %9s",
		"arm", "gp/slot-hr", "abs diff", "pct", "sold profit", "incl. value", "GP/cycle", "drawdown", "slot-h", "evidence")
	row := func(p PortfolioResult, d *PortfolioDiff) {
		e := p.Replay.Economics
		abs, pct := "—", "—"
		if d != nil {
			abs, pct = "unavailable", "unavailable"
			if d.GPPerSlotHour != nil {
				abs = fmt.Sprintf("%+.1f", *d.GPPerSlotHour)
				pct = fmt.Sprintf("%+.1f%%", d.GPPerSlotHourPct)
			}
		}
		w("  %-44s %11s %11s %9s %12.0f %12s %11.0f %11.0f %9.1f %9s",
			p.Arm, optRate(e.RealizedGPPerSlotHour), abs, pct, e.SoldProfitGP, optRate(e.ValuationInclusiveProfitGP),
			p.Replay.GPPerCycle, e.Losses.MaxDrawdownGP, e.OccupiedSlotHours, e.Evidence)
	}
	row(ctl, nil)
	for _, arm := range arms {
		d, err := Diff(arm, ctl)
		if err != nil {
			return "", err
		}
		row(arm, &d)
	}
	return out.String(), nil
}

func optRate(v *float64) string {
	if v == nil {
		return "unavailable"
	}
	return fmt.Sprintf("%.1f", *v)
}
