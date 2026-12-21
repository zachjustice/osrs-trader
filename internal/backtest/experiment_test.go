package backtest

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

// TestReplayRecordsItsExperiment pins the report half of the experiment
// identity: a control replay's JSON carries no experiment field at all, so
// it is byte-for-byte what it was before identities existed, and a named
// experiment's replay records its name and parameters.
func TestReplayRecordsItsExperiment(t *testing.T) {
	var cases []replayCoreCase
	loadFixture(t, "replay_core_parity.json", &cases)
	var c *replayCoreCase
	for i := range cases {
		if len(cases[i].Want.ErrorLines) == 0 && cases[i].Want.Cycles > 0 {
			c = &cases[i]
			break
		}
	}
	if c == nil {
		t.Fatal("no replay_core_parity case produces cycles")
	}
	cfg := &config.Config{
		AvailableGold: c.Cfg.AvailableGold, NSlots: c.Cfg.NSlots,
		HorizonHours: c.Cfg.HorizonHours, SellWindowHours: c.Cfg.SellWindowHours,
		MinProfitPerSlot: c.Cfg.MinProfitPerSlot, MinNetMargin: c.Cfg.MinNetMargin,
	}
	items := make([]itemSeries, len(c.Items))
	for i, it := range c.Items {
		b5 := make([]series.Row, len(it.Buckets5m))
		for j, r := range it.Buckets5m {
			b5[j] = r.toRow()
		}
		items[i] = itemSeries{Meta: evaluate.ItemMeta{ID: it.ID, Name: it.Name, Limit: it.Limit, Members: it.Members}, Buckets5m: b5}
	}

	control, err := replay(items, cfg, c.EndTS, false, "", evaluate.Experiment{}, true)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(control)
	if err != nil {
		t.Fatal(err)
	}
	if control.Experiment != nil || strings.Contains(string(raw), `"experiment"`) {
		t.Errorf("control replay reports an experiment: %+v", control.Experiment)
	}

	// Recency half-lives equal to the windows are the control's numbers
	// under a named identity.
	exp, err := evaluate.NewExperiment("recency-half-life", map[string]float64{
		"buy_half_life_h": cfg.HorizonHours, "sell_half_life_h": cfg.SellWindowHours})
	if err != nil {
		t.Fatal(err)
	}
	arm, err := replay(items, cfg, c.EndTS, false, "", exp, true)
	if err != nil {
		t.Fatal(err)
	}
	want := &evaluate.ExperimentIdentity{Name: "recency-half-life", Params: map[string]float64{
		"buy_half_life_h": cfg.HorizonHours, "sell_half_life_h": cfg.SellWindowHours}}
	if !reflect.DeepEqual(arm.Experiment, want) {
		t.Errorf("experiment identity = %+v, want %+v", arm.Experiment, want)
	}
	arm.Experiment = nil
	if !reflect.DeepEqual(arm, control) {
		t.Errorf("coupled recency half-lives moved the replay:\n arm=%+v\n control=%+v", arm, control)
	}
}

// TestPinnedWindowsReplayAtThePinnedWindows: a pinned-windows replay is the
// control replayed on a configuration with those windows -- the decisions
// are priced at them, the legacy grid steps by the pinned buy window, and
// every Offer keeps the pinned deadlines -- under its experiment identity.
func TestPinnedWindowsReplayAtThePinnedWindows(t *testing.T) {
	serveClockMapping(t)
	path := seedClockStore(t, nil)
	exp, err := evaluate.ParseExperiment("pinned-windows:buy_window_h=2,sell_window_h=3")
	if err != nil {
		t.Fatal(err)
	}
	run := func(cfg *config.Config, exp evaluate.Experiment) *Result {
		t.Helper()
		res, err := Run(context.Background(), cfg, Options{Source: SourceDB, TopN: 3, RankByScore: true,
			Trace: true, ExportDecisions: true, Experiment: exp})
		if err != nil {
			t.Fatalf("replay: %v", err)
		}
		return res
	}
	arm := run(clockCfg(t, path, 1, 1), exp)
	control := run(clockCfg(t, path, 2, 3), evaluate.Experiment{})
	if arm.StepHours != 2 {
		t.Errorf("the legacy grid steps by %vh, want the pinned 2h buy window", arm.StepHours)
	}
	if arm.Experiment == nil || arm.Experiment.Name != "pinned-windows" {
		t.Fatalf("experiment identity = %+v", arm.Experiment)
	}
	if len(arm.Trace) == 0 {
		t.Fatal("the replay traded nothing, so the pinned deadlines were never walked")
	}
	arm.Experiment = nil
	if !reflect.DeepEqual(arm, control) {
		t.Error("a pinned-windows replay differs from the control at those windows")
	}
}
