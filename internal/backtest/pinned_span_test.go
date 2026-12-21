package backtest

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

// spanBase is an arbitrary 5m-aligned epoch second. Nothing in replay reads
// the wall clock, so the absolute value is irrelevant -- only the spacing is.
const spanBase int64 = 1787000000 - 1787000000%300

// spanItems builds `n` synthetic items each carrying `hours` of dense 5m
// buckets from spanBase. The prices are a slow oscillation with steady
// volume: enough for evaluate.Evaluate to run without erroring, and
// deliberately NOT tuned to pass the strategy's profit filters. These tests
// assert on the decision GRID, which replayWithStart derives before any
// candidate is scored, so whether a cycle chooses anything is irrelevant to
// them -- cyclePnls gets one entry per cycle either way.
func spanItems(n int, hours float64) []itemSeries {
	buckets := int(hours * 12)
	out := make([]itemSeries, 0, n)
	for i := 0; i < n; i++ {
		rows5m := make([]series.Row, 0, buckets)
		for b := 0; b < buckets; b++ {
			ts := spanBase + int64(b)*bucketSeconds5m
			wave := 4.0 * math.Sin(float64(b)/24.0)
			low := 1000.0 + float64(i)*100 + wave
			high := low + 40.0
			vol := 500.0
			rows5m = append(rows5m, series.Row{
				Timestamp:       ts,
				AvgLowPrice:     &low,
				AvgHighPrice:    &high,
				LowPriceVolume:  &vol,
				HighPriceVolume: &vol,
			})
		}
		out = append(out, itemSeries{
			Meta:      evaluate.ItemMeta{ID: int64(1000 + i), Name: "synthetic", Limit: 10000},
			Buckets5m: rows5m,
			Buckets1h: aggregate1h(rows5m),
		})
	}
	return out
}

func spanCfg(horizonH, sellH float64) *config.Config {
	return &config.Config{
		AvailableGold:    50_000_000,
		NSlots:           8,
		HorizonHours:     horizonH,
		SellWindowHours:  sellH,
		MinProfitPerSlot: 100,
		MinNetMargin:     0.0,
	}
}

const spanHours = 40.0

func hoursAfterBase(h float64) int64 { return spanBase + int64(h*3600) }

// TestReplayUnpinnedArmsDisagreeOnLastDecision is the "today" behaviour this
// plan exists to change, pinned so it cannot come back silently. With no
// --last-decision-ts, the last cycle start is DERIVED as
// `last bucket - horizon - sell_window`, so a short-horizon arm decides
// later -- and therefore on more, and more recent, market data -- than a
// long-horizon arm over the identical dataset. Two arms whose reports look
// equally plausible were never scored over the same period.
func TestReplayUnpinnedArmsDisagreeOnLastDecision(t *testing.T) {
	items := spanItems(2, spanHours)

	short, err := replayWithStart(items, spanCfg(0.5, 0.5), nil, nil, nil, false, "", evaluate.Experiment{}, true)
	if err != nil {
		t.Fatalf("short arm: unexpected error: %v", err)
	}
	long, err := replayWithStart(items, spanCfg(2, 2), nil, nil, nil, false, "", evaluate.Experiment{}, true)
	if err != nil {
		t.Fatalf("long arm: unexpected error: %v", err)
	}

	if short.LastDecisionTS == long.LastDecisionTS {
		t.Fatalf("unpinned arms agreed on LastDecisionTS (%d); the derived cap is supposed to move with horizon+sell_window",
			short.LastDecisionTS)
	}
	// The short arm gets the later cap, by exactly the difference in
	// (horizon + sell_window): 1h vs 4h of reserved outcome window.
	if got, want := short.LastDecisionTS-long.LastDecisionTS, int64(3*3600); got != want {
		t.Errorf("derived cap gap: got %ds, want %ds (the arms' horizon+sell_window difference)", got, want)
	}
	if short.LastDecisionTS <= long.LastDecisionTS {
		t.Errorf("the SHORT arm should decide later: short=%d long=%d", short.LastDecisionTS, long.LastDecisionTS)
	}
	if short.StepHours != 0.5 || long.StepHours != 2 {
		t.Errorf("StepHours: got short=%v long=%v, want 0.5 and 2 (the grid steps by the buy horizon)",
			short.StepHours, long.StepHours)
	}
}

// TestReplayPinnedArmsShareTheDecisionGrid is the fixed behaviour: given one
// pinned (startTS, lastDecisionTS) triple, two arms agree on every field a
// sweep can legitimately assert on. Cycles, EndTS and Items are NOT among
// them -- the grid steps by each arm's own horizon, and item selection is
// the thing being measured.
func TestReplayPinnedArmsShareTheDecisionGrid(t *testing.T) {
	items := spanItems(2, spanHours)
	// startTS is the first scoreable start (base + LookbackHours);
	// lastDecisionTS is `last bucket - widest arm's (H+S)`, minus a quarter
	// hour so the cap deliberately does NOT sit on either arm's grid step.
	startTS := hoursAfterBase(evaluate.LookbackHours)
	lastDecisionTS := hoursAfterBase(spanHours - 4 - 0.75)

	short, err := replayWithStart(items, spanCfg(0.5, 0.5), &startTS, nil, &lastDecisionTS, false, "", evaluate.Experiment{}, true)
	if err != nil {
		t.Fatalf("short arm: unexpected error: %v", err)
	}
	long, err := replayWithStart(items, spanCfg(2, 2), &startTS, nil, &lastDecisionTS, false, "", evaluate.Experiment{}, true)
	if err != nil {
		t.Fatalf("long arm: unexpected error: %v", err)
	}

	if short.StartTS != long.StartTS {
		t.Errorf("StartTS must match across arms: short=%d long=%d", short.StartTS, long.StartTS)
	}
	if short.StartTS != startTS {
		t.Errorf("StartTS: got %d, want the pinned start %d", short.StartTS, startTS)
	}
	if short.LastDecisionTS != long.LastDecisionTS {
		t.Errorf("LastDecisionTS must match across arms: short=%d long=%d", short.LastDecisionTS, long.LastDecisionTS)
	}
	if short.LastDecisionTS != lastDecisionTS {
		t.Errorf("LastDecisionTS: got %d, want the pinned cap %d", short.LastDecisionTS, lastDecisionTS)
	}
	if short.UniverseSize != long.UniverseSize {
		t.Errorf("UniverseSize must match across arms: short=%d long=%d", short.UniverseSize, long.UniverseSize)
	}
	if short.UniverseSize != len(items) {
		t.Errorf("UniverseSize: got %d, want %d (every item offered to the selection loop)", short.UniverseSize, len(items))
	}
	// EndTS is the last grid POINT, so it sits within one step of the cap --
	// per arm, with each arm's own step. It is not equal across arms.
	for _, arm := range []struct {
		name string
		res  *Result
	}{{"short", short}, {"long", long}} {
		step := int64(arm.res.StepHours * 3600)
		if arm.res.EndTS > lastDecisionTS {
			t.Errorf("%s arm: EndTS %d exceeds the pinned cap %d", arm.name, arm.res.EndTS, lastDecisionTS)
		}
		if lastDecisionTS-arm.res.EndTS >= step {
			t.Errorf("%s arm: EndTS %d is more than one step (%ds) below the cap %d",
				arm.name, arm.res.EndTS, step, lastDecisionTS)
		}
	}
	// The cap was chosen off-grid for both arms, so this documents that
	// EndTS legitimately differs -- the exact thing an earlier draft of the
	// plan wrongly proposed asserting equal.
	if short.EndTS == long.EndTS {
		t.Errorf("this fixture's cap was chosen off both arms' grids; EndTS should differ (both %d)", short.EndTS)
	}
}

// TestReplayLastDecisionOverRunRefuses: a cap the data cannot cover is a
// refusal, not a shorter replay. Silently truncating to the derived cap is
// precisely the failure mode a sweep cannot detect.
func TestReplayLastDecisionOverRunRefuses(t *testing.T) {
	items := spanItems(2, spanHours)
	// The last bucket sits one 5m step inside spanHours, so the (2,2) arm's
	// derived cap is base + 40h - 5m - 4h. Ask for base+38h: over-run for
	// that arm, comfortably inside the (0.5,0.5) arm's reach.
	lastTS := spanBase + int64(spanHours*3600) - bucketSeconds5m
	lastDecisionTS := hoursAfterBase(38)
	wantShortfall := fmt.Sprintf("short by %.1fh", float64(lastDecisionTS-(lastTS-4*3600))/3600.0)

	res, err := replayWithStart(items, spanCfg(2, 2), nil, nil, &lastDecisionTS, false, "", evaluate.Experiment{}, true)
	if res != nil {
		t.Errorf("an over-run must return no Result, got: %+v", res)
	}
	if err == nil {
		t.Fatal("expected an error for a --last-decision-ts the data cannot cover")
	}
	if _, ok := err.(*InsufficientDataError); !ok {
		t.Fatalf("expected *InsufficientDataError, got %T: %v", err, err)
	}
	msg := err.Error()
	for _, want := range []string{"--last-decision-ts", "over-runs", wantShortfall} {
		if !strings.Contains(msg, want) {
			t.Errorf("over-run message must name %q, got: %s", want, msg)
		}
	}
	// The same fixture with the SHORTER arm succeeds at that same cap, which
	// is the whole point: the refusal is per-arm, so a sweep sees exactly
	// which arm could not honour the pinned triple.
	if _, err := replayWithStart(items, spanCfg(0.5, 0.5), nil, nil, &lastDecisionTS, false, "", evaluate.Experiment{}, true); err != nil {
		t.Errorf("the 0.5h arm can cover this cap and must not refuse: %v", err)
	}
}

// TestReplayLastDecisionBeforeFirstStart covers the interaction between the
// new cap and the pre-existing `lastStart < firstStart` bail-out: when the
// caller's own cap is what makes the grid empty, the message must say so
// rather than blaming the data's span.
func TestReplayLastDecisionBeforeFirstStart(t *testing.T) {
	items := spanItems(1, spanHours)
	lastDecisionTS := hoursAfterBase(evaluate.LookbackHours - 2)

	res, err := replayWithStart(items, spanCfg(0.5, 0.5), nil, nil, &lastDecisionTS, false, "", evaluate.Experiment{}, true)
	if res != nil {
		t.Errorf("expected no Result, got: %+v", res)
	}
	if _, ok := err.(*InsufficientDataError); !ok {
		t.Fatalf("expected *InsufficientDataError, got %T: %v", err, err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "--last-decision-ts") || !strings.Contains(msg, "lookback") {
		t.Errorf("expected a message blaming the cap and naming the lookback requirement, got: %s", msg)
	}
	if strings.Contains(msg, "Not enough history to backtest") {
		t.Errorf("the data here is ample; the message must not blame the data's span: %s", msg)
	}
}
