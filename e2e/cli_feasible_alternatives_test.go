package e2e

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

var feasibleAltsIdentity = &experimentIdentity{Name: "feasible-alternatives", Params: map[string]float64{}}

// altQuote mirrors the Quote fields explain reports for a plan.
type altQuote struct {
	Buy       int     `json:"buy"`
	Sell      int     `json:"sell"`
	Qty       int     `json:"qty"`
	EBought   float64 `json:"e_bought"`
	EProfit   float64 `json:"e_profit"`
	SlotHours float64 `json:"slot_hours"`
	Score     float64 `json:"score"`
}

type altCheck struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
}

type altPlan struct {
	Rank            int        `json:"rank"`
	Capital         int64      `json:"capital"`
	ResidualHolding float64    `json:"residual_holding"`
	Quote           altQuote   `json:"quote"`
	Checks          []altCheck `json:"checks"`
}

// altExplain mirrors what `flip explain --json` adds under
// feasible-alternatives.
type altExplain struct {
	Rejected     *string   `json:"rejected"`
	Best         *altQuote `json:"best"`
	Alternatives *struct {
		PricedPlans int       `json:"priced_plans"`
		Retained    []altPlan `json:"retained"`
		Dominated   []altPlan `json:"dominated"`
		Infeasible  []altPlan `json:"infeasible"`
	} `json:"alternatives"`
	LiveAllocation *struct {
		CapacityReasons []string  `json:"capacity_reasons"`
		Alternative     int       `json:"alternative"`
		FullQty         int       `json:"full_qty"`
		Placed          *altQuote `json:"placed"`
	} `json:"live_allocation"`
}

func failed(cs []altCheck) []string {
	var out []string
	for _, c := range cs {
		if !c.Passed {
			out = append(out, c.Name)
		}
	}
	return out
}

// TestExplainFeasibleAlternativesExperiment: explain under
// feasible-alternatives reports the Bond's priced plans as retained,
// dominated and infeasible, with the control's own plan chosen and a
// runner-up; and against too little gold for the chosen plan it places the
// runner-up, where live-rerank caps the chosen plan or, a gp short of one
// unit of it, places nothing. The same identity reproduces the same
// report, and the control reports no alternatives.
func TestExplainFeasibleAlternativesExperiment(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	minProfit := int64(0)
	w.WriteConfig(t, harness.Config{MinProfitPerSlot: &minProfit})
	args := defaultExplainArgs(t, w, "13190")
	run := func(args []string, extra ...string) string {
		return w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(append([]string{}, args...), extra...)...).Stdout
	}
	decode := func(stdout string) altExplain {
		t.Helper()
		var out altExplain
		if err := json.Unmarshal([]byte(stdout), &out); err != nil {
			t.Fatalf("invalid JSON: %v\n%s", err, stdout)
		}
		return out
	}

	controlJSON := run(args, "--json")
	if strings.Contains(controlJSON, `"alternatives"`) {
		t.Errorf("control explain reports alternatives:\n%s", controlJSON)
	}
	if human := run(args); strings.Contains(human, "Alternatives:") {
		t.Errorf("control explain report lists alternatives:\n%s", human)
	}
	control := decode(controlJSON)

	rich := withGold(args, 10_000_000_000)
	stdout := run(rich, "--experiment", "feasible-alternatives", "--json")
	if again := run(rich, "--experiment", "feasible-alternatives", "--json"); again != stdout {
		t.Error("the same experiment identity explained the Bond differently")
	}
	if exp, _ := decodeExperiment(t, stdout); !reflect.DeepEqual(exp, feasibleAltsIdentity) {
		t.Errorf("identity = %+v, want %+v", exp, feasibleAltsIdentity)
	}
	got := decode(stdout)
	a := got.Alternatives
	if got.Rejected != nil || a == nil || len(a.Retained) < 2 || len(a.Infeasible) == 0 {
		t.Fatalf("the Bond keeps no runner-up and no infeasible plan, so the fixture proves nothing:\n%s", stdout)
	}
	if *got.Best != *control.Best || a.Retained[0].Quote != *got.Best {
		t.Errorf("chose %+v (retained[0] %+v); the control's feasible plan is %+v", *got.Best, a.Retained[0].Quote, *control.Best)
	}
	for i, alt := range a.Retained {
		if alt.Rank != i+1 || failed(alt.Checks) != nil || alt.Capital != int64(alt.Quote.Buy)*int64(alt.Quote.Qty) ||
			(i > 0 && alt.Quote.Score > a.Retained[i-1].Quote.Score) {
			t.Errorf("retained %d: %+v", i+1, alt)
		}
	}
	for _, alt := range a.Infeasible {
		if failed(alt.Checks) == nil {
			t.Errorf("infeasible plan %+v fails no check", alt.Quote)
		}
	}
	if l := got.LiveAllocation; l == nil || l.Alternative != 1 || l.Placed == nil || *l.Placed != *got.Best || len(l.CapacityReasons) != 0 {
		t.Errorf("10,000,000,000 gold: live_allocation = %+v, want the chosen plan whole", l)
	}

	chosen, runnerUp := a.Retained[0].Quote, a.Retained[1].Quote
	if runnerUp.Buy >= chosen.Buy {
		t.Fatalf("the runner-up buys at %d, not below the chosen %d, so gold cannot prefer it", runnerUp.Buy, chosen.Buy)
	}
	// 50,000,000 gold buys only 4 of the chosen plan's units; 4 of the
	// runner-up's, re-read at that size, score higher than the chosen plan
	// capped to 4.
	gold := int64(50_000_000)
	if int64(chosen.Buy)*int64(chosen.Qty) <= gold {
		t.Fatalf("the chosen plan costs %d, which 50,000,000 gold does not constrain", int64(chosen.Buy)*int64(chosen.Qty))
	}
	capped := decode(run(withGold(args, gold), "--experiment", "feasible-alternatives", "--json"))
	rerank := decode(run(withGold(args, gold), "--experiment", "live-rerank", "--json"))
	l, rl := capped.LiveAllocation, rerank.LiveAllocation
	if l == nil || l.Placed == nil || rl == nil || rl.Placed == nil {
		t.Fatalf("at %d gold: feasible-alternatives %+v, live-rerank %+v", gold, l, rl)
	}
	if l.Alternative != 2 || l.Placed.Buy != runnerUp.Buy || l.Placed.Qty != int(gold/int64(runnerUp.Buy)) ||
		!reflect.DeepEqual(l.CapacityReasons, []string{"gold"}) || l.FullQty != chosen.Qty {
		t.Errorf("at %d gold placed alternative %d %+v reasons %v, want the runner-up at %d for gold",
			gold, l.Alternative, *l.Placed, l.CapacityReasons, gold/int64(runnerUp.Buy))
	}
	if rl.Placed.Buy != chosen.Buy || l.Placed.Score <= rl.Placed.Score {
		t.Errorf("live-rerank placed %+v; want the chosen plan at a lower Score than the runner-up's %v", *rl.Placed, l.Placed.Score)
	}

	short := chosen.Buy - 1
	broke := decode(run(withGold(args, int64(short)), "--experiment", "feasible-alternatives", "--json"))
	if l := broke.LiveAllocation; l == nil || l.Placed == nil || l.Alternative != 2 || l.Placed.Qty != 1 {
		t.Errorf("a gp short of one chosen unit: live_allocation = %+v, want one unit of the runner-up", l)
	}
	if l := decode(run(withGold(args, int64(short)), "--experiment", "live-rerank", "--json")).LiveAllocation; l == nil || l.Placed != nil {
		t.Errorf("a gp short of one chosen unit, live-rerank placed %+v; it has no other plan", l)
	}

	human := run(withGold(args, gold), "--experiment", "feasible-alternatives")
	for _, want := range []string{
		"Experiment: feasible-alternatives\n",
		fmt.Sprintf("Alternatives: %d retained, %d dominated, %d failing a Quote check, of %d priced plans",
			len(a.Retained), len(a.Dominated), len(a.Infeasible), a.PricedPlans),
		fmt.Sprintf("  chosen    #1: buy %d → sell %d, qty %d  ", chosen.Buy, chosen.Sell, chosen.Qty),
		fmt.Sprintf("  runner-up #2: buy %d → sell %d, qty %d  ", runnerUp.Buy, runnerUp.Sell, runnerUp.Qty),
		fmt.Sprintf("  infeasible:   buy %d → sell %d, qty %d fails ", a.Infeasible[0].Quote.Buy, a.Infeasible[0].Quote.Sell, a.Infeasible[0].Quote.Qty),
		fmt.Sprintf("  placed:      alternative #2, buy %d → sell %d, qty %d of %d  (Capacity reasons: gold)\n",
			runnerUp.Buy, runnerUp.Sell, l.Placed.Qty, chosen.Qty),
	} {
		if !strings.Contains(human, want) {
			t.Errorf("feasible-alternatives explain report does not contain %q:\n%s", want, human)
		}
	}
}

// altDecisions mirrors the replay rows the experiment adds to.
type altDecisions struct {
	Decisions []struct {
		TS    int64 `json:"ts"`
		Items []struct {
			ItemID          int64    `json:"item_id"`
			Evaluation      string   `json:"evaluation"`
			Allocation      string   `json:"allocation"`
			CapacityReasons []string `json:"capacity_reasons"`
			Plan            *struct {
				Pick        int `json:"pick"`
				Alternative int `json:"alternative"`
				Qty         int `json:"qty"`
			} `json:"plan"`
			Outcome *struct {
				Buy  int `json:"buy"`
				Sell int `json:"sell"`
				Qty  int `json:"qty"`
			} `json:"outcome"`
		} `json:"items"`
	} `json:"decisions"`
}

// The clock fixture from 5,000,000 gold and three Slots: at this decision
// the gold cannot take item 565's chosen plan whole, and its runner-up
// re-read at the size the gold allows scores higher.
const (
	altBacktestItem    = int64(565)
	altBacktestTS      = int64(1787215500)
	altBacktestContext = `{"gold": 5000000, "slots": 3}`
)

// TestBacktestFeasibleAlternativesExperiment: a DB replay under
// feasible-alternatives names the experiment, and every allocated row names
// the alternative it placed; each decision places at most one Offer per
// item within its Slots, and the first within its gold. Under gold one
// decision places item 565's runner-up, where live-rerank places another
// plan or none. The same identity reproduces the same report, and the
// control exports no alternative.
func TestBacktestFeasibleAlternativesExperiment(t *testing.T) {
	t.Parallel()
	w, fw := clockWorkdir(t)
	path := writePersonalContext(t, w, "personal.json", altBacktestContext)
	args := append(append([]string{}, holdingsSchedule...), "--decisions", "--personal-context", path)
	run := func(extra ...string) string {
		return w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(append([]string{}, args...), extra...)...).Stdout
	}
	decode := func(stdout string) altDecisions {
		t.Helper()
		var out altDecisions
		if err := json.Unmarshal([]byte(stdout), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	if control := run("--json"); strings.Contains(control, `"alternative"`) {
		t.Errorf("control replay exports an alternative:\n%s", control)
	}
	stdout := run("--experiment", "feasible-alternatives", "--json")
	if again := run("--experiment", "feasible-alternatives", "--json"); again != stdout {
		t.Error("the same experiment identity replayed differently")
	}
	if exp, _ := decodeExperiment(t, stdout); !reflect.DeepEqual(exp, feasibleAltsIdentity) {
		t.Errorf("identity = %+v, want %+v", exp, feasibleAltsIdentity)
	}
	got := decode(stdout)
	if len(got.Decisions) == 0 {
		t.Fatal("no decisions exported")
	}
	found := false
	for di, d := range got.Decisions {
		seen, picks := map[int64]bool{}, 0
		var spent int64
		for _, row := range d.Items {
			if row.Allocation != "allocated" {
				if row.Plan != nil {
					t.Errorf("decision %d item %d: plan %+v on a %s row", d.TS, row.ItemID, row.Plan, row.Allocation)
				}
				continue
			}
			p, o := row.Plan, row.Outcome
			if p == nil || o == nil || p.Alternative < 1 || p.Qty != o.Qty || seen[row.ItemID] {
				t.Errorf("decision %d item %d: allocated with plan %+v outcome %+v", d.TS, row.ItemID, p, o)
				continue
			}
			seen[row.ItemID] = true
			picks++
			spent += int64(o.Buy) * int64(o.Qty)
			if d.TS == altBacktestTS && row.ItemID == altBacktestItem {
				found = p.Alternative == 2 && reflect.DeepEqual(row.CapacityReasons, []string{"gold"})
			}
		}
		if picks > 3 || (di == 0 && spent > 5_000_000) {
			t.Errorf("decision %d: %d picks spending %d from 5,000,000 gold and 3 Slots", d.TS, picks, spent)
		}
	}
	if !found {
		t.Fatalf("decision %d does not place item %d's runner-up for gold:\n%s", altBacktestTS, altBacktestItem, stdout)
	}

	var exp, rerank [2]int
	for i, out := range []altDecisions{got, decode(run("--experiment", "live-rerank", "--json"))} {
		for _, d := range out.Decisions {
			for _, row := range d.Items {
				if d.TS == altBacktestTS && row.ItemID == altBacktestItem && row.Outcome != nil {
					if i == 0 {
						exp = [2]int{row.Outcome.Buy, row.Outcome.Sell}
					} else {
						rerank = [2]int{row.Outcome.Buy, row.Outcome.Sell}
					}
				}
			}
		}
	}
	if exp == rerank {
		t.Errorf("live-rerank placed item %d at the same prices %v; the runner-up is a different plan", altBacktestItem, exp)
	}

	text := run("--experiment", "feasible-alternatives")
	for _, want := range []string{
		"Experiment: feasible-alternatives",
		fmt.Sprintf("decision ts=%d item=%d ", altBacktestTS, altBacktestItem),
		"allocation=allocated capacity_reasons=gold pick=1 alternative=2 qty=",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("feasible-alternatives text report lacks %q:\n%s", want, text)
		}
	}
}
