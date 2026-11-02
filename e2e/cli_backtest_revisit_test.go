package e2e

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type backtestRevisitSchedule struct {
	OffsetSeconds int64 `json:"offset_seconds"`
	EverySeconds  int64 `json:"every_seconds"`
	Count         int   `json:"count"`
	FirstTS       int64 `json:"first_ts"`
	LastTS        int64 `json:"last_ts"`
}

type backtestRevisit struct {
	Mode        string                   `json:"mode"`
	Sensitivity bool                     `json:"sensitivity"`
	Actions     []string                 `json:"actions"`
	Schedule    *backtestRevisitSchedule `json:"schedule"`
}

type backtestRevisitTrace struct {
	ItemID          int64
	Bought          int
	SellPlacedTS    int64
	BuyCancelledTS  int64
	BuyDepartedTS   int64
	SellCancelledTS int64
	SellDepartedTS  int64
}

type backtestRevisitReport struct {
	Clock   backtestJSONClock      `json:"clock"`
	Revisit backtestRevisit        `json:"revisit"`
	Trace   []backtestRevisitTrace `json:"Trace"`
}

// The clock schedule's first decision plus a 30m offset, every 2h, through
// the cutoff 1787237100.
var manualRevisits = []int64{1787195700, 1787202900, 1787210100, 1787217300, 1787224500, 1787231700}

// TestBacktestRevisitPolicy: without a revisit flag the report labels the
// zero-delay sensitivity case, and naming it explicitly reproduces that run
// byte for byte; --revisit-policy manual reports its action order and
// resolved schedule, and every collection, cancellation and sell placement
// it traces lands on one of those revisits.
func TestBacktestRevisitPolicy(t *testing.T) {
	t.Parallel()
	w, fw := clockWorkdir(t)
	schedule := []string{"backtest", "--source", "db", "--horizon", "120", "--trace",
		"--decision-start-ts", clockStartTS, "--decision-step", clockStep, "--decision-count", clockCount, "--cutoff-ts", clockCutoff}
	run := func(extra ...string) string {
		return w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(append([]string{}, schedule...), extra...)...).Stdout
	}
	decode := func(stdout string) backtestRevisitReport {
		var got backtestRevisitReport
		if err := json.Unmarshal([]byte(stdout), &got); err != nil {
			t.Fatalf("backtest --json: invalid JSON: %v\n%s", err, stdout)
		}
		return got
	}

	implicit := run("--json")
	explicit := run("--json", "--revisit-policy", "zero-delay")
	if implicit != explicit {
		t.Errorf("--revisit-policy zero-delay changed the default report:\ndefault  %s\nexplicit %s", implicit, explicit)
	}
	zero := decode(implicit)
	if !reflect.DeepEqual(zero.Revisit, backtestRevisit{Mode: "zero-delay", Sensitivity: true}) {
		t.Errorf("default revisit = %+v, want the labelled zero-delay sensitivity case", zero.Revisit)
	}
	if text := run(); !strings.Contains(text, "Revisits: zero-delay (sensitivity case:") {
		t.Errorf("text report does not label the zero-delay case:\n%s", text)
	}

	manualArgs := []string{"--revisit-policy", "manual", "--revisit-every", "2h", "--revisit-offset", "30m"}
	manual := decode(run(append([]string{"--json"}, manualArgs...)...))
	want := backtestRevisit{Mode: "manual", Actions: []string{"collect", "cancel", "place-sell"},
		Schedule: &backtestRevisitSchedule{OffsetSeconds: 1800, EverySeconds: 7200, Count: len(manualRevisits),
			FirstTS: manualRevisits[0], LastTS: manualRevisits[len(manualRevisits)-1]}}
	if !reflect.DeepEqual(manual.Revisit, want) {
		t.Errorf("manual revisit = %+v (schedule %+v), want %+v", manual.Revisit, manual.Revisit.Schedule, want.Schedule)
	}
	if !reflect.DeepEqual(manual.Clock, zero.Clock) {
		t.Errorf("the revisit policy moved the clock: %+v vs %+v", manual.Clock, zero.Clock)
	}
	if len(manual.Trace) == 0 {
		t.Fatal("the manual arm placed no Offer, so the policy is untested")
	}
	sells := 0
	for _, tr := range manual.Trace {
		for name, ts := range map[string]int64{"buy cancelled": tr.BuyCancelledTS, "buy collected": tr.BuyDepartedTS,
			"sell placed": tr.SellPlacedTS, "sell cancelled": tr.SellCancelledTS, "sell collected": tr.SellDepartedTS} {
			if ts != 0 && !slices.Contains(manualRevisits, ts) {
				t.Errorf("item %d: %s at %d, which is not a declared revisit", tr.ItemID, name, ts)
			}
		}
		if tr.SellPlacedTS != 0 {
			sells++
			if tr.SellPlacedTS != tr.BuyDepartedTS || tr.Bought == 0 {
				t.Errorf("item %d: sell placed at %d, buy collected at %d with %d bought", tr.ItemID, tr.SellPlacedTS, tr.BuyDepartedTS, tr.Bought)
			}
		}
	}
	if sells == 0 {
		t.Error("no manual trade reached a sell, so placement at collection is untested")
	}

	text := run(manualArgs...)
	if !strings.Contains(text, "Revisits: manual   every: 2h0m0s   offset: 30m0s   revisits: 6 (1787195700..1787231700)   actions: collect, cancel, place-sell") {
		t.Errorf("text report does not describe the manual policy:\n%s", text)
	}
}

// TestBacktestRevisitRejections: every malformed revisit request is a usage
// error that prints no report.
func TestBacktestRevisitRejections(t *testing.T) {
	t.Parallel()
	w, fw := clockWorkdir(t)
	schedule := []string{"--decision-ts", "1787193900", "--cutoff-ts", clockCutoff}
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"unknown policy", append([]string{"--revisit-policy", "hourly"}, schedule...), "--revisit-policy must be 'zero-delay' or 'manual'"},
		{"manual on the legacy grid", []string{"--revisit-policy", "manual", "--revisit-every", "1h"}, "--revisit-policy manual needs a decision schedule"},
		{"manual without an interval", append([]string{"--revisit-policy", "manual"}, schedule...), "--revisit-policy manual requires --revisit-every"},
		{"interval without manual", append([]string{"--revisit-every", "1h"}, schedule...), "--revisit-every and --revisit-offset apply only to --revisit-policy manual"},
		{"zero interval", append([]string{"--revisit-policy", "manual", "--revisit-every", "0s"}, schedule...), "revisit schedule: every must be greater than zero"},
		{"first revisit after cutoff", append([]string{"--revisit-policy", "manual", "--revisit-every", "1h", "--revisit-offset", "20h"}, schedule...),
			"revisit schedule: the first revisit 1787265900 is after the accounting cutoff 1787237100"},
	}
	for _, c := range cases {
		res := w.Run(t, fw.BaseURL(), marketFixtureNow, append([]string{"backtest", "--source", "db"}, c.args...)...)
		if res.ExitCode != 1 {
			t.Errorf("%s: exit %d, want 1\nstdout:%s\nstderr:%s", c.name, res.ExitCode, res.Stdout, res.Stderr)
			continue
		}
		if !strings.Contains(res.Stderr, c.want) {
			t.Errorf("%s: want a message containing %q, got:\nstderr:%s", c.name, c.want, res.Stderr)
		}
		if backtestCyclesRe.MatchString(res.Stdout) {
			t.Errorf("%s: a refused request must print no report, got:\n%s", c.name, res.Stdout)
		}
	}
}
