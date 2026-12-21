package e2e

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// jointExecution mirrors `best.joint_execution` in `flip explain --json`.
type jointExecution struct {
	Bought           float64 `json:"bought"`
	Sold             float64 `json:"sold"`
	Held             float64 `json:"held"`
	SoldProfit       float64 `json:"sold_profit"`
	HoldingValuation float64 `json:"holding_valuation"`
	EconomicProfit   float64 `json:"economic_profit"`
	ProfitSD         float64 `json:"profit_sd"`
	ProfitLower      float64 `json:"profit_lower"`
	BuySlotHours     float64 `json:"buy_slot_hours"`
	SellSlotHours    float64 `json:"sell_slot_hours"`
	MeanSlotHours    float64 `json:"mean_slot_hours"`
	NoBuyShare       float64 `json:"no_buy_share"`
	Support          struct {
		Paths         int     `json:"paths"`
		NEff          float64 `json:"n_eff"`
		SpanHours     float64 `json:"span_hours"`
		BucketMinutes float64 `json:"bucket_minutes"`
		BuyWindowH    float64 `json:"buy_window_hours"`
		SellWindowH   float64 `json:"sell_window_hours"`
	} `json:"support"`
}

type jointExplain struct {
	Best *struct {
		Qty              int             `json:"qty"`
		EBought          float64         `json:"e_bought"`
		ESold            float64         `json:"e_sold"`
		EProfit          float64         `json:"e_profit"`
		EProfitCompleted float64         `json:"e_profit_completed"`
		SlotHours        float64         `json:"slot_hours"`
		Score            float64         `json:"score"`
		JointExecution   *jointExecution `json:"joint_execution"`
	} `json:"best"`
}

func closeTo(a, b float64) bool { return math.Abs(a-b) <= 1e-6*math.Max(1, math.Abs(b)) }

// TestExplainJointPathsExperiment: explain under joint-paths reports the
// paths' expected bought/sold/held units, sold profit apart from Holding
// valuation, mean occupancy and path support, in JSON and in the report,
// and the objective fields are those same values. The control shows none
// of it.
func TestExplainJointPathsExperiment(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, harness.Config{})
	args := defaultExplainArgs(t, w, "554")
	run := func(extra ...string) harness.Result {
		return w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(append([]string{}, args...), extra...)...)
	}

	control := run("--json")
	if strings.Contains(control.Stdout, "joint_execution") {
		t.Errorf("control explain reports joint_execution:\n%s", control.Stdout)
	}
	if human := run(); strings.Contains(human.Stdout, "paired buy-then-sell paths") || strings.Contains(human.Stdout, "Holding valuation") {
		t.Errorf("control explain reports the joint paths:\n%s", human.Stdout)
	}

	named := run("--experiment", "joint-paths", "--json")
	exp, _ := decodeExperiment(t, named.Stdout)
	if want := (&experimentIdentity{Name: "joint-paths", Params: map[string]float64{}}); !reflect.DeepEqual(exp, want) {
		t.Errorf("identity = %+v, want %+v", exp, want)
	}
	var out jointExplain
	if err := json.Unmarshal([]byte(named.Stdout), &out); err != nil {
		t.Fatal(err)
	}
	if out.Best == nil || out.Best.JointExecution == nil {
		t.Fatalf("joint-paths explain has no joint_execution:\n%s", named.Stdout)
	}
	b, j := out.Best, out.Best.JointExecution
	if j.Support.Paths == 0 || j.Bought == 0 {
		t.Fatalf("the fixture exercises no paths: %+v", j)
	}
	for _, f := range []struct {
		name      string
		got, want float64
	}{
		{"sold+held", j.Sold + j.Held, j.Bought},
		{"economic_profit", j.EconomicProfit, j.SoldProfit + j.HoldingValuation},
		{"mean_slot_hours", j.MeanSlotHours, j.BuySlotHours + j.SellSlotHours},
		{"e_bought", b.EBought, j.Bought}, {"e_sold", b.ESold, j.Sold},
		{"e_profit", b.EProfit, j.ProfitLower}, {"e_profit_completed", b.EProfitCompleted, j.SoldProfit},
		{"slot_hours", b.SlotHours, j.MeanSlotHours}, {"score", b.Score, j.ProfitLower / j.MeanSlotHours},
	} {
		if !closeTo(f.got, f.want) {
			t.Errorf("%s = %v, want %v", f.name, f.got, f.want)
		}
	}
	if j.ProfitLower > j.EconomicProfit {
		t.Errorf("profit_lower %v above economic_profit %v", j.ProfitLower, j.EconomicProfit)
	}

	human := run("--experiment", "joint-paths").Stdout
	for _, want := range []string{
		"Experiment: joint-paths\n",
		fmt.Sprintf("  paths:       %d paired buy-then-sell paths on %.0fm buckets", j.Support.Paths, j.Support.BucketMinutes),
		fmt.Sprintf("n_eff %.1f over %.1fh; %.0f%% bought nothing", j.Support.NEff, j.Support.SpanHours, j.NoBuyShare*100),
		fmt.Sprintf("  units:       expect %.1f bought, %.1f sold, %.1f held of %d ordered", j.Bought, j.Sold, j.Held, b.Qty),
		"  sold profit: ", " realized  Holding valuation ",
		fmt.Sprintf("  occupancy:   mean %.2fh buy + %.2fh sell = %.2fh physical Slot time", j.BuySlotHours, j.SellSlotHours, j.MeanSlotHours),
		"not a confidence bound on the searched ratio",
	} {
		if !strings.Contains(human, want) {
			t.Errorf("joint-paths explain report does not contain %q:\n%s", want, human)
		}
	}
}

// TestBacktestJointPathsExperiment: a DB replay runs under joint-paths,
// names it in both reports, and is priced by it: on this fixture the joint
// objective chooses a different deployment from the control's.
func TestBacktestJointPathsExperiment(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	minProfit := int64(100)
	minMargin := 0.0
	w.WriteConfig(t, harness.Config{MinProfitPerSlot: &minProfit, MinNetMargin: &minMargin,
		TradeHorizonMinutes: []int{120}})
	w.SeedMarket(t, harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl"))
	base := []string{"backtest", "--source", "db", "--item-ids", "555,440,557,558,892"}
	run := func(extra ...string) harness.Result {
		return w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(append([]string{}, base...), extra...)...)
	}

	_, control := decodeExperiment(t, run("--json").Stdout)
	res := run("--experiment", "joint-paths", "--json")
	exp, raw := decodeExperiment(t, res.Stdout)
	if want := (&experimentIdentity{Name: "joint-paths", Params: map[string]float64{}}); !reflect.DeepEqual(exp, want) {
		t.Errorf("identity = %+v, want %+v", exp, want)
	}
	if raw["economics"] == nil || string(raw["economics"]) == string(control["economics"]) {
		t.Errorf("joint-paths replay economics match the control's, so the experiment priced nothing:\n%s", raw["economics"])
	}
	if human := run("--experiment", "joint-paths"); !strings.Contains(human.Stdout, "Experiment: joint-paths\n") {
		t.Errorf("human report does not name joint-paths:\n%s", human.Stdout)
	}
}
