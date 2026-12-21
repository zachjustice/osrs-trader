package backtest

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
)

// This file is an env-gated EXPERIMENT DRIVER, not a regression test. It
// exists to run a sweep the shipped CLI cannot express: fix the buy window
// at H = 1h and vary the sell window S over {0.5, 1, 2, 4}.
// config.tierWindows splits a tier 50/50 (`return h, h`), so --horizon moves
// BOTH windows together and can only ever produce S == H; the former
// horizon_hours / sell_window_hours keys are in config.RemovedKeys, so a
// hand-written config.yaml is refused too. HorizonHours and SellWindowHours
// are nonetheless plain fields on *config.Config and runDBWithStart takes
// one directly, so an IN-PACKAGE driver can set them independently even
// though no operator can.
//
// It follows internal/experiment/panel's convention: absent its env vars it
// skips, so an ordinary `go test ./internal/...` never opens the operator's
// real databases. See panel/support.go (Env/ErrNotConfigured) and
// panel/helpers_test.go (setup) for the originals.
//
// It asserts only on what is STRUCTURAL -- that the arms are comparable and
// that the new fields are populated. It deliberately asserts no directional
// threshold on GPPerHour or GPPerSlotH: those are market-dependent
// measurements, and the plan is explicit that if the two metrics agree the
// answer is to say so, not to tune the experiment until they disagree.

const (
	// envSweepOut names the directory the arm table is written to, and
	// doubles as the gate: unset, the driver skips.
	envSweepOut = "SWEEP_SLOT_OUT"
)

// errSweepNotConfigured means the driver's env vars are absent, i.e. this
// is an ordinary test run and the driver should skip.
var errSweepNotConfigured = errors.New("backtest: set SWEEP_SLOT_OUT to run the sell-window sweep")

// The pinned span, shared by every arm.
//
// sweepLastDecisionTS is endTS - H - S for the LONGEST arm (H=1h, S=4h),
// which is the arm the derived edge (lastTS - horizonS - sellWindowS) binds
// on. Every arm is pinned to it, which is the whole point: an arm that
// cannot reach it refuses with an *InsufficientDataError rather than
// silently scoring a shorter period.
const (
	sweepEndTS          int64 = 1788110100
	sweepStartTS        int64 = 1787500000
	sweepLastDecisionTS int64 = 1788092100
	sweepTopN                 = 75 // the CLI default
	sweepHorizonH             = 1.0
)

// sweepSellWindows are the arms: the sell window in hours, buy window fixed.
var sweepSellWindows = []float64{0.5, 1.0, 2.0, 4.0}

// sweepSetup reads the driver environment, or skips, and loads the
// operator's config with its DB paths resolved against the repo root.
// internal/backtest is TWO levels down, not three.
func sweepSetup(t *testing.T) (string, *config.Config) {
	t.Helper()
	outDir := os.Getenv(envSweepOut)
	if outDir == "" {
		t.Skip(errSweepNotConfigured.Error())
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join("..", "..")
	cfg, err := config.LoadConfig(filepath.Join(root, "config.yaml"), config.Overrides{})
	if err != nil {
		t.Fatal(err)
	}
	cfg.DBPath = filepath.Join(root, cfg.DBPath)
	cfg.JournalPath = filepath.Join(root, cfg.JournalPath)
	return outDir, cfg
}

// rankDesc returns the arm indices ordered by key, best first.
func rankDesc(arms []float64, key func(int) float64) []int {
	idx := make([]int, len(arms))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return key(idx[a]) > key(idx[b]) })
	return idx
}

// orderString renders a ranking as an S-value ordering, e.g. "4 > 2 > 1 > 0.5".
func orderString(order []int) string {
	parts := make([]string, len(order))
	for i, j := range order {
		parts[i] = fmt.Sprintf("%g", sweepSellWindows[j])
	}
	return strings.Join(parts, " > ")
}

// TestSweepSellWindowSlotAccounting asks: with the buy window pinned at 1h
// and one pinned decision span, does GPPerHour rank the sell-window arms
// differently from GPPerSlotH, and are the long-S arms the ones that move?
//
// Each arm is a full DB replay and takes roughly a minute or two, so run
// this with a generous -timeout.
func TestSweepSellWindowSlotAccounting(t *testing.T) {
	outDir, base := sweepSetup(t)

	startTS, endTS, lastDecisionTS := sweepStartTS, sweepEndTS, sweepLastDecisionTS
	results := make([]*Result, len(sweepSellWindows))

	for i, s := range sweepSellWindows {
		// COPY the config per arm. TierConfig's doc comment warns that the
		// receiver is shared across tiers on the web scheduler's path;
		// never mutate a shared *Config in place.
		arm := *base
		arm.HorizonHours = sweepHorizonH
		arm.SellWindowHours = s

		res, err := runDBWithStart(context.Background(), &arm, sweepTopN,
			&startTS, &endTS, &lastDecisionTS, nil,
			false /*trace*/, evaluate.Experiment{}, nil, true /*rankByScore*/, replayExports{}, nil)
		if err != nil {
			var ide *InsufficientDataError
			if errors.As(err, &ide) {
				t.Fatalf("arm S=%g refused the pinned span: %v", s, err)
			}
			t.Fatalf("arm S=%g: %v", s, err)
		}
		results[i] = res
	}

	// The arms are only comparable if they decided over the same grid start,
	// the same right-edge cap, and the same item universe. EndTS and Cycles
	// may legitimately differ -- see Result's field comments: EndTS is the
	// last cycle START, which lands within one StepHours of the cap, and
	// Cycles is denominated in horizon-length cycles.
	ref := results[0]
	for i, res := range results {
		if res.StartTS != ref.StartTS {
			t.Errorf("arm S=%g: StartTS %d != %d (arms not comparable)",
				sweepSellWindows[i], res.StartTS, ref.StartTS)
		}
		if res.LastDecisionTS != ref.LastDecisionTS {
			t.Errorf("arm S=%g: LastDecisionTS %d != %d (arms not comparable)",
				sweepSellWindows[i], res.LastDecisionTS, ref.LastDecisionTS)
		}
		if res.UniverseSize != ref.UniverseSize {
			t.Errorf("arm S=%g: UniverseSize %d != %d (arms not comparable)",
				sweepSellWindows[i], res.UniverseSize, ref.UniverseSize)
		}
		if res.Economics.RealizedGPPerSlotHour == nil {
			t.Errorf("arm S=%g: occupied Slot-hours are %v, expected a positive realized occupancy",
				sweepSellWindows[i], res.Economics.OccupiedSlotHours)
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "sell-window sweep, H=%gh fixed, start_ts=%d end_ts=%d last_decision_ts=%d top_n=%d\n\n",
		sweepHorizonH, sweepStartTS, sweepEndTS, sweepLastDecisionTS, sweepTopN)
	fmt.Fprintf(&b, "%5s %7s %6s %11s %6s %14s %12s %12s %10s %11s %9s %9s %10s %10s\n",
		"S", "cycles", "stepH", "end_ts", "univ", "total", "gp/cycle", "gp/hour",
		"slot_h", "gp/slot-hr", "buyTouch", "buyFrac", "sellTouch", "sellFrac")
	for i, res := range results {
		fmt.Fprintf(&b, "%5g %7d %6.2f %11d %6d %14.0f %12.0f %12.0f %10.1f %11.1f %9.3f %9.3f %10.3f %10.3f\n",
			sweepSellWindows[i], res.Cycles, res.StepHours, res.EndTS, res.UniverseSize,
			res.Total, res.GPPerCycle, res.GPPerHour, res.Economics.OccupiedSlotHours, realizedRate(res),
			res.RealBuyTouch, res.MeanBuyFrac, res.RealSellTouch, res.MeanSellFrac)
	}

	byHour := rankDesc(sweepSellWindows, func(i int) float64 { return results[i].GPPerHour })
	bySlot := rankDesc(sweepSellWindows, func(i int) float64 { return realizedRate(results[i]) })
	agree := true
	for i := range byHour {
		if byHour[i] != bySlot[i] {
			agree = false
			break
		}
	}
	fmt.Fprintf(&b, "\nranking by gp/hour:    %s\n", orderString(byHour))
	fmt.Fprintf(&b, "ranking by gp/slot-hr: %s\n", orderString(bySlot))
	if agree {
		fmt.Fprintf(&b, "orderings AGREE -- the free option was not the dominant effect here.\n")
	} else {
		fmt.Fprintf(&b, "orderings DISAGREE -- the two metrics rank the arms differently.\n")
	}
	// Per-arm rank movement, so it is visible whether the long-S arms are
	// the ones that move.
	rankOf := func(order []int) map[int]int {
		m := make(map[int]int, len(order))
		for r, j := range order {
			m[j] = r + 1
		}
		return m
	}
	rh, rs := rankOf(byHour), rankOf(bySlot)
	fmt.Fprintf(&b, "\n%5s %12s %12s %8s\n", "S", "rank gp/hr", "rank gp/slotH", "move")
	for i := range sweepSellWindows {
		fmt.Fprintf(&b, "%5g %12d %12d %+8d\n", sweepSellWindows[i], rh[i], rs[i], rh[i]-rs[i])
	}

	t.Log("\n" + b.String())
	if err := os.WriteFile(filepath.Join(outDir, "sweep-sellwindow.txt"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// realizedRate is res's realized gp/slot-hr for a sweep table; every arm has
// already been checked to have one.
func realizedRate(res *Result) float64 {
	if rate := res.Economics.RealizedGPPerSlotHour; rate != nil {
		return *rate
	}
	return math.NaN()
}
