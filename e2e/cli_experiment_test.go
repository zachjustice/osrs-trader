package e2e

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// experimentIdentity mirrors the `experiment` object `flip backtest --json`
// and `flip explain --json` report when a research experiment ran.
type experimentIdentity struct {
	Name   string             `json:"name"`
	Params map[string]float64 `json:"params"`
}

type experimentReport struct {
	Experiment *experimentIdentity `json:"experiment"`
}

func decodeExperiment(t *testing.T, stdout string) (*experimentIdentity, map[string]json.RawMessage) {
	t.Helper()
	var report experimentReport
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, stdout)
	}
	if err := json.Unmarshal([]byte(stdout), &raw); err != nil {
		t.Fatal(err)
	}
	return report.Experiment, raw
}

const recencySpec = "recency-half-life:buy_half_life_h=1.5,sell_half_life_h=0.5"

var recencyIdentity = &experimentIdentity{Name: "recency-half-life",
	Params: map[string]float64{"buy_half_life_h": 1.5, "sell_half_life_h": 0.5}}

// assertListsValidExperiments checks a refusal names every registered
// experiment, so an operator who mistyped one can see the alternatives.
func assertListsValidExperiments(t *testing.T, res harness.Result, reason string) {
	t.Helper()
	if res.ExitCode != 1 {
		t.Errorf("exit %d, want 1\nstdout:%s\nstderr:%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	for _, want := range []string{reason, "valid experiments:", "recency-half-life:buy_half_life_h=", "sell_half_life_h=", "relative-touch", "wide-grid"} {
		if !strings.Contains(res.Stderr, want) {
			t.Errorf("refusal does not mention %q:\n%s", want, res.Stderr)
		}
	}
}

// TestBacktestExperimentIdentity: a replay names the experiment it ran
// under in both reports, each legacy flag is an alias producing the
// identical report, and the control's report has no experiment field.
func TestBacktestExperimentIdentity(t *testing.T) {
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

	control := run("--json")
	exp, raw := decodeExperiment(t, control.Stdout)
	if exp != nil || raw["experiment"] != nil {
		t.Errorf("control replay reports an experiment: %s", raw["experiment"])
	}
	if string(raw["Cycles"]) == "0" || len(raw["Items"]) <= len("null") {
		t.Fatalf("the fixture replay chose nothing, so no arm is exercised:\n%s", control.Stdout)
	}
	if human := run(); strings.Contains(human.Stdout, "Experiment:") {
		t.Errorf("control human report names an experiment:\n%s", human.Stdout)
	}

	for _, name := range []string{"wide-grid", "relative-touch"} {
		named := run("--experiment", name, "--json")
		alias := run("--"+name, "--json")
		if named.Stdout != alias.Stdout {
			t.Errorf("--%s and --experiment %s report differently:\n alias=%s\n named=%s", name, name, alias.Stdout, named.Stdout)
		}
		exp, _ := decodeExperiment(t, named.Stdout)
		if want := (&experimentIdentity{Name: name, Params: map[string]float64{}}); !reflect.DeepEqual(exp, want) {
			t.Errorf("--experiment %s identity = %+v, want %+v", name, exp, want)
		}
		if human := run("--" + name); !strings.Contains(human.Stdout, "Experiment: "+name+"\n") {
			t.Errorf("--%s human report does not name its experiment:\n%s", name, human.Stdout)
		}
	}

	exp, _ = decodeExperiment(t, run("--experiment", recencySpec, "--json").Stdout)
	if !reflect.DeepEqual(exp, recencyIdentity) {
		t.Errorf("recency identity = %+v, want %+v", exp, recencyIdentity)
	}
	if human := run("--experiment", recencySpec); !strings.Contains(human.Stdout, "Experiment: "+recencySpec+"\n") {
		t.Errorf("human report does not name %s:\n%s", recencySpec, human.Stdout)
	}

	// The api source cannot replay an experiment, and says so rather than
	// quietly running the control.
	api := w.MustRun(t, fw.BaseURL(), marketFixtureNow, "backtest", "--source", "api", "--experiment", "wide-grid")
	if !strings.Contains(api.Stdout, "Experiment wide-grid replay currently requires --source db.") {
		t.Errorf("api experiment replay = %s", api.Stdout)
	}
}

// TestBacktestRejectsInvalidExperiment: an unknown name, an invalid
// parameter, or two experiments at once fail before any config or data is
// read.
func TestBacktestRejectsInvalidExperiment(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	assertListsValidExperiments(t, w.Run(t, "", 0, "backtest", "--experiment", "bogus"), `unknown experiment "bogus"`)
	assertListsValidExperiments(t, w.Run(t, "", 0, "backtest", "--experiment", "recency-half-life:buy_half_life_h=1"),
		"missing parameter sell_half_life_h")
	assertListsValidExperiments(t, w.Run(t, "", 0, "backtest", "--experiment", "recency-half-life:buy_half_life_h=x,sell_half_life_h=1"),
		`buy_half_life_h="x" is not a number`)
	assertListsValidExperiments(t, w.Run(t, "", 0, "backtest", "--experiment", "wide-grid:alpha=1"), `unknown parameter "alpha"`)
	for _, args := range [][]string{
		{"--wide-grid", "--relative-touch"},
		{"--wide-grid", "--experiment", "relative-touch"},
	} {
		res := w.Run(t, "", 0, append([]string{"backtest"}, args...)...)
		if res.ExitCode != 1 || !strings.Contains(res.Stderr, "pass at most one experiment") {
			t.Errorf("%v = exit %d stderr %q, want a refusal naming one experiment at most", args, res.ExitCode, res.Stderr)
		}
	}
}

// TestExplainExperimentIdentity: explain records the experiment it priced
// the item under, --wide-grid is an alias for --experiment wide-grid, and
// the control's report has no experiment field.
func TestExplainExperimentIdentity(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, harness.Config{})
	args := defaultExplainArgs(t, w, "554")
	run := func(extra ...string) harness.Result {
		return w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(append([]string{}, args...), extra...)...)
	}

	control := run("--json")
	if exp, raw := decodeExperiment(t, control.Stdout); exp != nil || raw["experiment"] != nil {
		t.Errorf("control explain reports an experiment: %s", raw["experiment"])
	}
	if human := run(); strings.Contains(human.Stdout, "Experiment:") {
		t.Errorf("control explain names an experiment:\n%s", human.Stdout)
	}

	named := run("--experiment", "wide-grid", "--json")
	if alias := run("--wide-grid", "--json"); alias.Stdout != named.Stdout {
		t.Errorf("--wide-grid and --experiment wide-grid explain differently:\n alias=%s\n named=%s", alias.Stdout, named.Stdout)
	}
	exp, _ := decodeExperiment(t, named.Stdout)
	if want := (&experimentIdentity{Name: "wide-grid", Params: map[string]float64{}}); !reflect.DeepEqual(exp, want) {
		t.Errorf("wide-grid identity = %+v, want %+v", exp, want)
	}

	exp, _ = decodeExperiment(t, run("--experiment", recencySpec, "--json").Stdout)
	if !reflect.DeepEqual(exp, recencyIdentity) {
		t.Errorf("recency identity = %+v, want %+v", exp, recencyIdentity)
	}
	if human := run("--experiment", recencySpec); !strings.Contains(human.Stdout, "Experiment: "+recencySpec+"\n") {
		t.Errorf("explain does not name %s:\n%s", recencySpec, human.Stdout)
	}

	assertListsValidExperiments(t, w.Run(t, fw.BaseURL(), marketFixtureNow, append(append([]string{}, args...), "--experiment", "bogus")...),
		`unknown experiment "bogus"`)
	assertListsValidExperiments(t, w.Run(t, fw.BaseURL(), marketFixtureNow, append(append([]string{}, args...), "--experiment", "recency-half-life:buy_half_life_h=NaN,sell_half_life_h=1")...),
		"is not finite")
}
