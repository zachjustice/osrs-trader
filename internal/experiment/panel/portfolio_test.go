package panel_test

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/backtest"
	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/experiment/panel"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
)

// portfolioBase is an hour-aligned origin for the replay fixture.
const portfolioBase = int64(1700 * 3600)

// portfolioFixture writes 48h of dense 5m buckets for items 1..3 -- a slow
// oscillation with a spread the strategy trades at a low profit floor --
// fakes /mapping, and returns a config reading them.
func portfolioFixture(t *testing.T) *config.Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "market.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for b := range int64(48 * 12) {
		window := map[int64]store.Row{}
		for id := int64(1); id <= 3; id++ {
			low := 1000*id + int64(25*math.Sin(2*math.Pi*float64(b)/float64(4+id)))
			high := low + 90
			window[id] = store.Row{AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 300, LowPriceVolume: 300}
		}
		if _, err := st.InsertWindow(portfolioBase+b*300, window); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `[{"id":1,"name":"one","limit":5000,"members":false},`+
			`{"id":2,"name":"two","limit":5000,"members":false},`+
			`{"id":3,"name":"three","limit":5000,"members":false}]`)
	}))
	t.Cleanup(server.Close)
	t.Setenv("FLIP_API_BASE", server.URL)

	cfg := config.Default()
	cfg.DBPath = path
	cfg.CacheDir = t.TempDir()
	cfg.HorizonHours, cfg.SellWindowHours = 1, 1
	cfg.MinProfitPerSlot, cfg.MinNetMargin = 100, 0
	return &cfg
}

func fixtureComparison(t *testing.T) panel.PortfolioComparison {
	t.Helper()
	clock, err := panel.WindowClock(portfolioBase+26*3600, portfolioBase+33*3600, 3600, 1800, 2*3600)
	if err != nil {
		t.Fatal(err)
	}
	return panel.PortfolioComparison{
		Clock:    clock,
		Personal: &backtest.PersonalContext{Gold: 3_000_000, Slots: 3},
		Universe: backtest.UniverseTopVolume, TopN: 3, HoldingMark: backtest.MarkBid,
	}
}

// TestPanelArmEqualsDirectCanonicalReplay runs a panel arm and the control
// through the panel and through backtest.Run directly, with the same
// experiment identity, clock, Personal context and assumptions written out
// by hand, and requires identical results -- so every Portfolio figure the
// panel reports is the canonical replay's, gold, Slots and Holdings carried
// across decisions -- and the panel's arm-versus-control difference to be
// the difference of the two direct replays' own figures.
func TestPanelArmEqualsDirectCanonicalReplay(t *testing.T) {
	cfg := portfolioFixture(t)
	cmp := fixtureComparison(t)
	exp, err := evaluate.NewExperiment("recency-half-life", map[string]float64{"buy_half_life_h": 0.05, "sell_half_life_h": 0.05})
	if err != nil {
		t.Fatal(err)
	}

	direct := func(e evaluate.Experiment) *backtest.Result {
		t.Helper()
		res, err := backtest.Run(context.Background(), cfg, backtest.Options{
			Source: backtest.SourceDB, Universe: backtest.UniverseTopVolume, TopN: 3, RankByScore: true,
			Schedule: &backtest.Schedule{
				Every:    &backtest.ScheduleEvery{StartTS: portfolioBase + 26*3600, StepSeconds: 3600, Count: 8},
				CutoffTS: portfolioBase + 35*3600,
				Revisit:  &backtest.RevisitSchedule{EverySeconds: 1800},
			},
			Personal:    &backtest.PersonalContext{Gold: 3_000_000, Slots: 3},
			HoldingMark: backtest.MarkBid,
			Experiment:  e,
		})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	results := map[string]panel.PortfolioResult{}
	wants := map[string]*backtest.Result{}
	for _, e := range []evaluate.Experiment{{}, exp} {
		got, err := cmp.Run(context.Background(), cfg, e)
		if err != nil {
			t.Fatal(err)
		}
		want := direct(e)
		if !reflect.DeepEqual(got.Replay, want) {
			t.Fatalf("%s: panel replay differs from the direct canonical replay:\n panel  %+v\n direct %+v", e, got.Replay.Economics, want.Economics)
		}
		if want.Economics.RealizedGPPerSlotHour == nil || want.Economics.OccupiedSlotHours == 0 {
			t.Fatalf("%s: fixture must trade so the comparison is not vacuous: %+v", e, want.Economics)
		}
		if !reflect.DeepEqual(got.Replay.Experiment, e.Identity()) {
			t.Fatalf("%s: replay reports experiment %+v", e, got.Replay.Experiment)
		}
		results[e.String()], wants[e.String()] = got, want
	}

	arm, ctl := wants[exp.String()], wants["control"]
	if reflect.DeepEqual(arm.Economics, ctl.Economics) {
		t.Fatalf("fixture must separate the arm from the control, or the difference proves nothing: %+v", ctl.Economics)
	}
	d, err := panel.Diff(results[exp.String()], results["control"])
	if err != nil {
		t.Fatal(err)
	}
	wantRate := *arm.Economics.RealizedGPPerSlotHour - *ctl.Economics.RealizedGPPerSlotHour
	if d.GPPerSlotHour == nil || *d.GPPerSlotHour != wantRate {
		t.Errorf("gp/slot-hr difference = %v, want %v", d.GPPerSlotHour, wantRate)
	}
	if want := arm.Economics.SoldProfitGP - ctl.Economics.SoldProfitGP; d.SoldProfitGP != want {
		t.Errorf("sold profit difference = %v, want %v", d.SoldProfitGP, want)
	}
	if want := arm.GPPerCycle - ctl.GPPerCycle; d.GPPerCycle != want {
		t.Errorf("GP per cycle difference = %v, want %v", d.GPPerCycle, want)
	}
	if want := arm.Economics.Losses.MaxDrawdownGP - ctl.Economics.Losses.MaxDrawdownGP; d.MaxDrawdownGP != want {
		t.Errorf("drawdown difference = %v, want %v", d.MaxDrawdownGP, want)
	}
}

// TestPanelDiffRefusesArmsOnDifferentAssumptions: an arm replayed with other
// resources or on another clock is not comparable with the control, so the
// panel refuses the difference rather than attributing the assumptions to
// the experiment.
func TestPanelDiffRefusesArmsOnDifferentAssumptions(t *testing.T) {
	cfg := portfolioFixture(t)
	cmp := fixtureComparison(t)
	ctl, err := cmp.Run(context.Background(), cfg, evaluate.Experiment{})
	if err != nil {
		t.Fatal(err)
	}

	richer := cmp
	richer.Personal = &backtest.PersonalContext{Gold: 9_000_000, Slots: 3}
	later := cmp
	later.Clock.CutoffTS += 3600
	otherCfg := *cfg
	otherCfg.AvailableGold += 10_000_000
	type variant struct {
		c   panel.PortfolioComparison
		cfg *config.Config
	}
	for name, v := range map[string]variant{
		"personal context": {richer, cfg}, "clock": {later, cfg}, "config": {cmp, &otherCfg},
	} {
		arm, err := v.c.Run(context.Background(), v.cfg, evaluate.Experiment{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := panel.Diff(arm, ctl); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s differs: Diff error = %v, want one naming the %s", name, err, name)
		}
		if _, err := panel.RenderPortfolio(ctl, arm); err == nil {
			t.Errorf("%s differs: RenderPortfolio rendered an incomparable arm", name)
		}
	}
}

// TestRenderPortfolioReadsTheReplayContract pins that the panel's Portfolio
// table prints the replay's own figures and computes none: a control whose
// replay reports no realized rate is shown as unavailable, although its sold
// profit and Slot-hours would divide, and an arm's difference is
// unavailable with it.
func TestRenderPortfolioReadsTheReplayContract(t *testing.T) {
	result := func(rate *float64, sold, gpPerCycle, drawdown float64) panel.PortfolioResult {
		return panel.PortfolioResult{Arm: fmt.Sprintf("arm-%v", sold), Replay: &backtest.Result{
			Clock:      backtest.Clock{Mode: backtest.ClockSchedule, Decisions: []int64{1, 2}, CutoffTS: 9, SHA256: "clock"},
			GPPerCycle: gpPerCycle,
			Economics: backtest.Economics{Version: backtest.EconomicsVersion, SoldProfitGP: sold, OccupiedSlotHours: 10,
				RealizedGPPerSlotHour: rate, Losses: backtest.LossTail{MaxDrawdownGP: drawdown}},
		}}
	}
	rate := func(v float64) *float64 { return &v }

	table, err := panel.RenderPortfolio(result(nil, 1200, 77, 300), result(rate(150), 1500, 88, 50))
	if err != nil {
		t.Fatal(err)
	}
	ctlRow, armRow := tableRow(t, table, "arm-1200"), tableRow(t, table, "arm-1500")
	if ctlRow[1] != "unavailable" || ctlRow[4] != "1200" || ctlRow[6] != "77" || ctlRow[7] != "300" {
		t.Errorf("control row = %v, want the replay's unavailable rate, 1200 sold, 77 GP/cycle, 300 drawdown", ctlRow)
	}
	if armRow[1] != "150.0" || armRow[2] != "unavailable" || armRow[3] != "unavailable" {
		t.Errorf("arm row = %v, want its own 150.0 rate and an unavailable difference", armRow)
	}

	table, err = panel.RenderPortfolio(result(rate(100), 1200, 77, 300), result(rate(130), 1500, 88, 50))
	if err != nil {
		t.Fatal(err)
	}
	if armRow = tableRow(t, table, "arm-1500"); armRow[2] != "+30.0" || armRow[3] != "+30.0%" {
		t.Errorf("arm row = %v, want an absolute and a percentage difference of +30", armRow)
	}
	if strings.Contains(table, panel.ConditionalLabel) {
		t.Errorf("a Portfolio table carries the conditional diagnostic label:\n%s", table)
	}
}

func tableRow(t *testing.T, table, arm string) []string {
	t.Helper()
	for _, line := range strings.Split(table, "\n") {
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == arm {
			return fields
		}
	}
	t.Fatalf("no row for %s in:\n%s", arm, table)
	return nil
}

func TestWindowClockSharesOneScheduleAcrossArms(t *testing.T) {
	clock, err := panel.WindowClock(3601, 4*3600+10, 3600, 900, 5400)
	if err != nil {
		t.Fatal(err)
	}
	want := backtest.Schedule{
		Every:    &backtest.ScheduleEvery{StartTS: 2 * 3600, StepSeconds: 3600, Count: 3},
		CutoffTS: 4*3600 + 5400,
		Revisit:  &backtest.RevisitSchedule{EverySeconds: 900},
	}
	if !reflect.DeepEqual(clock, want) {
		t.Fatalf("clock = %+v (every %+v), want %+v", clock, clock.Every, want)
	}
	if _, err := panel.WindowClock(3601, 7000, 3600, 900, 5400); err == nil {
		t.Fatal("a window holding no decision built a clock")
	}
}

// TestConditionalDiagnosticsAreRankingsLabelledAsSuch: the conditional
// diagnostics rank candidates without spending gold -- a candidate no
// budget could cover still ranks -- and every section of them carries the
// conditional label ahead of its lines.
func TestConditionalDiagnosticsAreRankingsLabelledAsSuch(t *testing.T) {
	sample := func(id int64, buy, qty int, score float64) panel.Sample {
		return panel.Sample{RunTS: 100, ItemID: id, Quote: evaluate.Quote{Buy: buy, Qty: qty, NetUnit: score}}
	}
	byTick := map[int64][]panel.Sample{100: {
		sample(1, 10, 1, 1), sample(2, 2_000_000_000, 1_000, 3), sample(3, 10, 1, 2),
	}}
	ticks := []panel.Tick{{RunTS: 100}}
	byNet := func(s panel.Sample) float64 { return s.NetUnit() }
	top := panel.TopRanked(byTick, ticks, byNet, 2)
	if got := top[100]; len(got) != 2 || got[0].ItemID != 2 || got[1].ItemID != 3 {
		t.Fatalf("top 2 = %+v, want items 2 then 3 by score alone", got)
	}
	if overlap, shift := panel.RankAgreement(top, top); overlap != 1 || shift != 0 {
		t.Errorf("a ranking against itself: overlap %v shift %v, want 1 and 0", overlap, shift)
	}
	// Reversed, the top two are items 1 then 3: item 3 is shared, in second
	// place both times.
	reversed := panel.TopRanked(byTick, ticks, func(s panel.Sample) float64 { return -byNet(s) }, 2)
	if overlap, shift := panel.RankAgreement(reversed, top); overlap != 0.5 || shift != 0 {
		t.Errorf("reversed ranking: overlap %v shift %v, want 0.5 and 0", overlap, shift)
	}
	byID := func(s panel.Sample) float64 { return float64(s.ItemID) }
	if overlap, shift := panel.RankAgreement(panel.TopRanked(byTick, ticks, byID, 2), top); overlap != 1 || shift != 1 {
		t.Errorf("same items swapped: overlap %v shift %v, want 1 and 1", overlap, shift)
	}

	r := panel.NewConditionalReport("rank shift")
	r.Line("item 3 moved one place")
	lines := strings.Split(r.String(), "\n")
	if lines[0] != "rank shift" || !strings.Contains(lines[1], panel.ConditionalLabel) || lines[2] != "item 3 moved one place" {
		t.Errorf("conditional report = %q, want its title, the conditional label, then its lines", r.String())
	}
}
