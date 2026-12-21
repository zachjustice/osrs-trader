package e2e

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// backtestJSONClock is the report's clock identity: a legacy-grid replay
// carries only its mode, a controlled one its resolved schedule and cutoff.
type backtestJSONClock struct {
	Mode      string  `json:"mode"`
	Decisions []int64 `json:"decisions"`
	CutoffTS  int64   `json:"cutoff_ts"`
	SHA256    string  `json:"sha256"`
}

type backtestClockReport struct {
	Clock          backtestJSONClock     `json:"clock"`
	StartTS        int64                 `json:"start_ts"`
	EndTS          int64                 `json:"end_ts"`
	StepHours      float64               `json:"step_hours"`
	LastDecisionTS int64                 `json:"last_decision_ts"`
	Cycles         int                   `json:"Cycles"`
	Total          float64               `json:"Total"`
	MaxWindowTS    int64                 `json:"MaxWindowTS"`
	HasBuyTouch    bool                  `json:"HasBuyTouch"`
	Boundary       *backtestJSONBoundary `json:"boundary"`
	Trace          []backtestJSONTrace   `json:"Trace"`
}

// The fixture's 5m data runs 1787006700..1787272500, so the evaluator's 24h
// lookback allows a first decision at 1787093100. This schedule decides
// every 2h from well inside that span and stops counting outcomes 7h after
// its last decision -- shorter than the 480-minute tier's 4h + 4h, so the
// cutoff, not the windows, is what ends the long arm.
const (
	clockStartTS = "1787193900"
	clockStep    = "2h"
	clockCount   = "6"
	clockCutoff  = "1787237100"
)

var clockDecisions = []int64{1787193900, 1787201100, 1787208300, 1787215500, 1787222700, 1787229900}

// clockWorkdir seeds the market fixture with two configured tiers, so
// --horizon can pick either a 1h + 1h or a 4h + 4h arm.
func clockWorkdir(t *testing.T) (*harness.Workdir, *harness.FakeWiki) {
	t.Helper()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	minProfit := int64(100)
	minMargin := 0.0
	defaultTier := harness.SuiteTradeHorizonMinutes
	w.WriteConfig(t, harness.Config{MinProfitPerSlot: &minProfit, MinNetMargin: &minMargin,
		TradeHorizonMinutes:        []int{120, harness.SuiteTradeHorizonMinutes},
		DefaultTradeHorizonMinutes: &defaultTier})
	w.SeedMarket(t, harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl"))
	return w, fw
}

func decodeClockReport(t *testing.T, stdout string) backtestClockReport {
	t.Helper()
	var got backtestClockReport
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("backtest --json: invalid JSON: %v\n%s", err, stdout)
	}
	return got
}

// TestBacktestScheduleArmsShareDecisionsAndCutoff: two arms whose buy and
// sell windows differ, given one start/step/count schedule and one cutoff,
// report the same resolved decisions and cutoff, read nothing past it, and
// feeding the exported schedule back as an explicit list reproduces the run.
func TestBacktestScheduleArmsShareDecisionsAndCutoff(t *testing.T) {
	t.Parallel()
	w, fw := clockWorkdir(t)
	scheduleArgs := []string{"--decision-start-ts", clockStartTS, "--decision-step", clockStep,
		"--decision-count", clockCount, "--cutoff-ts", clockCutoff}

	arm := func(horizon string, schedule []string) backtestClockReport {
		args := append([]string{"backtest", "--source", "db", "--horizon", horizon, "--trace", "--json"}, schedule...)
		return decodeClockReport(t, w.MustRun(t, fw.BaseURL(), marketFixtureNow, args...).Stdout)
	}
	short := arm("120", scheduleArgs)
	long := arm("480", scheduleArgs)

	if !short.HasBuyTouch || !long.HasBuyTouch {
		t.Fatalf("an arm placed no Offer, so the comparison measures nothing: short %v long %v", short.HasBuyTouch, long.HasBuyTouch)
	}
	if reflect.DeepEqual(short.Trace, long.Trace) {
		t.Fatal("the arms traded identically, so they differ in nothing the clock could have mixed in")
	}
	cutoff, _ := strconv.ParseInt(clockCutoff, 10, 64)
	for name, got := range map[string]backtestClockReport{"120": short, "480": long} {
		if got.Clock.Mode != "schedule" || !reflect.DeepEqual(got.Clock.Decisions, clockDecisions) || got.Clock.CutoffTS != cutoff {
			t.Errorf("tier %s clock = %+v, want schedule %v cutoff %d", name, got.Clock, clockDecisions, cutoff)
		}
		if got.Cycles != len(clockDecisions) || got.StartTS != clockDecisions[0] || got.EndTS != clockDecisions[len(clockDecisions)-1] {
			t.Errorf("tier %s period = %d cycles %d..%d, want the schedule's", name, got.Cycles, got.StartTS, got.EndTS)
		}
		if got.StepHours != 2 {
			t.Errorf("tier %s step_hours = %v, want the declared 2h, not the buy window", name, got.StepHours)
		}
		if got.MaxWindowTS > cutoff {
			t.Errorf("tier %s read bucket %d past the cutoff %d", name, got.MaxWindowTS, cutoff)
		}
		if got.Boundary != nil && got.Boundary.TS != cutoff {
			t.Errorf("tier %s boundary %d is not the cutoff %d", name, got.Boundary.TS, cutoff)
		}
	}
	if short.Clock.SHA256 == "" || short.Clock.SHA256 != long.Clock.SHA256 {
		t.Errorf("clock sha256 differs across arms: %q vs %q", short.Clock.SHA256, long.Clock.SHA256)
	}

	decisions := make([]string, len(long.Clock.Decisions))
	for i, d := range long.Clock.Decisions {
		decisions[i] = strconv.FormatInt(d, 10)
	}
	replayed := arm("480", []string{"--decision-ts", strings.Join(decisions, ","),
		"--cutoff-ts", strconv.FormatInt(long.Clock.CutoffTS, 10)})
	if replayed.StepHours != 0 {
		t.Errorf("an explicit list declares no step, got step_hours %v", replayed.StepHours)
	}
	replayed.StepHours = long.StepHours
	if !reflect.DeepEqual(replayed, long) {
		t.Errorf("feeding the exported schedule back changed the report:\nexported %+v\nreplayed %+v", long, replayed)
	}

	text := w.MustRun(t, fw.BaseURL(), marketFixtureNow, append([]string{"backtest", "--source", "db"}, scheduleArgs...)...)
	if !strings.Contains(text.Stdout, "Clock: schedule   decisions: 6 (1787193900..1787229900)   cutoff: 1787237100   SHA-256: "+long.Clock.SHA256) {
		t.Errorf("text report does not identify the controlled clock:\n%s", text.Stdout)
	}
}

// TestBacktestLegacyClockIsNamed: the plain invocation still runs the
// legacy grid, and says so in both outputs so it cannot pass for a
// controlled comparison.
func TestBacktestLegacyClockIsNamed(t *testing.T) {
	t.Parallel()
	w, fw := clockWorkdir(t)
	got := decodeClockReport(t, w.MustRun(t, fw.BaseURL(), marketFixtureNow, "backtest", "--source", "db", "--json").Stdout)
	if !reflect.DeepEqual(got.Clock, backtestJSONClock{Mode: "legacy-grid"}) {
		t.Errorf("legacy clock = %+v, want only mode legacy-grid", got.Clock)
	}
	if got.StepHours != 4 {
		t.Errorf("legacy step_hours = %v, want the 480-minute tier's 4h buy window", got.StepHours)
	}
	text := w.MustRun(t, fw.BaseURL(), marketFixtureNow, "backtest", "--source", "db")
	if !strings.Contains(text.Stdout, "Clock: legacy-grid   step: 4h (the buy window); not a controlled comparison") {
		t.Errorf("text report does not name the legacy clock:\n%s", text.Stdout)
	}
}

// TestBacktestScheduleRejections: a malformed schedule is a usage error
// (exit 1, stderr), while a well-formed one the data cannot honour is an
// expected refusal (exit 0, stdout) like every other InsufficientDataError.
// Neither prints a report: the replay never moves a decision or the cutoff
// to make the request fit.
func TestBacktestScheduleRejections(t *testing.T) {
	t.Parallel()
	w, fw := clockWorkdir(t)
	cases := []struct {
		name     string
		args     []string
		exitCode int
		want     string
	}{
		{"unsorted", []string{"--decision-ts", "1787201100,1787193900", "--cutoff-ts", clockCutoff},
			1, "decision timestamps must be ascending, but 1787193900 (position 2) follows 1787201100"},
		{"duplicated", []string{"--decision-ts", "1787193900,1787193900", "--cutoff-ts", clockCutoff},
			1, "decision timestamp 1787193900 is duplicated"},
		{"zero step", []string{"--decision-start-ts", clockStartTS, "--decision-step", "0s", "--decision-count", "3", "--cutoff-ts", clockCutoff},
			1, "step must be greater than zero"},
		{"after cutoff", []string{"--decision-ts", "1787193900,1787240700", "--cutoff-ts", clockCutoff},
			1, "decision 1787240700 is at or after the accounting cutoff 1787237100"},
		{"no cutoff", []string{"--decision-ts", "1787193900"},
			1, "--cutoff-ts is required with a decision schedule"},
		{"incomplete generator", []string{"--decision-start-ts", clockStartTS, "--decision-count", "3", "--cutoff-ts", clockCutoff},
			1, "--decision-start-ts, --decision-step and --decision-count go together"},
		{"with legacy bound", []string{"--decision-ts", "1787193900", "--cutoff-ts", clockCutoff, "--last-decision-ts", "1787193900"},
			1, "replaces the legacy grid's start, end and last-decision bounds"},
		{"before lookback", []string{"--decision-ts", "1787090000,1787193900", "--cutoff-ts", clockCutoff},
			0, "Decision 1787090000 precedes the available lookback"},
		{"cutoff past data", []string{"--decision-ts", "1787193900", "--cutoff-ts", "1787280000"},
			0, "Accounting cutoff 1787280000 over-runs the collected data, which ends at 1787272500"},
	}
	for _, c := range cases {
		res := w.Run(t, fw.BaseURL(), marketFixtureNow, append([]string{"backtest", "--source", "db"}, c.args...)...)
		if res.ExitCode != c.exitCode {
			t.Errorf("%s: exit %d, want %d\nstdout:%s\nstderr:%s", c.name, res.ExitCode, c.exitCode, res.Stdout, res.Stderr)
			continue
		}
		out := res.Stdout
		if c.exitCode != 0 {
			out = res.Stderr
		}
		if !strings.Contains(out, c.want) {
			t.Errorf("%s: want a message containing %q, got:\nstdout:%s\nstderr:%s", c.name, c.want, res.Stdout, res.Stderr)
		}
		if backtestCyclesRe.MatchString(res.Stdout) {
			t.Errorf("%s: a refused schedule must print no report, got:\n%s", c.name, res.Stdout)
		}
	}
}
