package e2e

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

var liveRerankIdentity = &experimentIdentity{Name: "live-rerank", Params: map[string]float64{}}

// liveRerankQuote mirrors the fields of `best` and `live_allocation.placed`
// in `flip explain --json` that the experiment re-reads at the placed size.
type liveRerankQuote struct {
	Buy       int      `json:"buy"`
	Qty       int      `json:"qty"`
	EBought   float64  `json:"e_bought"`
	ESold     float64  `json:"e_sold"`
	FillH     *float64 `json:"fill_h"`
	EProfit   float64  `json:"e_profit"`
	SlotHours float64  `json:"slot_hours"`
	Score     float64  `json:"score"`
}

type liveRerankExplain struct {
	Rejected       *string          `json:"rejected"`
	Best           *liveRerankQuote `json:"best"`
	LiveAllocation *struct {
		Gold            int64            `json:"gold"`
		Slots           int              `json:"slots"`
		BuyLimit        int64            `json:"buy_limit"`
		FullQty         int              `json:"full_qty"`
		CapacityReasons []string         `json:"capacity_reasons"`
		Placed          *liveRerankQuote `json:"placed"`
	} `json:"live_allocation"`
}

// withGold is args with --gold's value replaced.
func withGold(args []string, gold int64) []string {
	out := append([]string{}, args...)
	for i := range out[:len(out)-1] {
		if out[i] == "--gold" {
			out[i+1] = strconv.FormatInt(gold, 10)
		}
	}
	return out
}

// TestExplainLiveRerankExperiment: explain under live-rerank allocates the
// item against --gold and --slots. With too little gold for the proposal it
// places a smaller order, names gold as the Capacity reason, and reports
// that order's own fill time, profit, Slot time and Score; with too little
// for one unit it places nothing. The control reports no allocation.
func TestExplainLiveRerankExperiment(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	minProfit := int64(100)
	w.WriteConfig(t, harness.Config{MinProfitPerSlot: &minProfit})
	args := defaultExplainArgs(t, w, "554")
	run := func(args []string, extra ...string) harness.Result {
		return w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(append([]string{}, args...), extra...)...)
	}
	decode := func(stdout string) liveRerankExplain {
		t.Helper()
		var out liveRerankExplain
		if err := json.Unmarshal([]byte(stdout), &out); err != nil {
			t.Fatalf("invalid JSON: %v\n%s", err, stdout)
		}
		return out
	}

	control := run(args, "--json")
	if strings.Contains(control.Stdout, "live_allocation") {
		t.Errorf("control explain reports live_allocation:\n%s", control.Stdout)
	}
	if human := run(args); strings.Contains(human.Stdout, "Live allocation") {
		t.Errorf("control explain reports a live allocation:\n%s", human.Stdout)
	}
	whole := run(args, "--experiment", "live-rerank", "--json")
	if exp, _ := decodeExperiment(t, whole.Stdout); !reflect.DeepEqual(exp, liveRerankIdentity) {
		t.Errorf("identity = %+v, want %+v", exp, liveRerankIdentity)
	}
	full := decode(whole.Stdout)
	if full.Rejected != nil || full.Best == nil || full.Best.Qty < 4 || full.Best.FillH == nil {
		t.Fatalf("Fire rune does not pass with a resizable proposal, so the fixture proves nothing:\n%s", whole.Stdout)
	}
	if l := full.LiveAllocation; l == nil || l.Placed == nil || l.Placed.Qty != full.Best.Qty || len(l.CapacityReasons) != 0 ||
		!closeTo(l.Placed.Score, full.Best.Score) {
		t.Errorf("50,000,000 gold: live_allocation = %+v, want the whole proposal placed with no Capacity reason", l)
	}

	gold := int64(full.Best.Buy) * int64(full.Best.Qty) / 3
	cappedRes := run(withGold(args, gold), "--experiment", "live-rerank", "--json")
	capped := decode(cappedRes.Stdout)
	l := capped.LiveAllocation
	if l == nil || l.Placed == nil {
		t.Fatalf("live_allocation at %d gold = %+v, want a placed order:\n%s", gold, l, cappedRes.Stdout)
	}
	p := l.Placed
	if want := int(gold / int64(full.Best.Buy)); p.Qty != want || l.FullQty != full.Best.Qty || l.Gold != gold || l.Slots != 8 {
		t.Errorf("placed %d of %d against %d gold and %d Slots, want %d of %d against %d and 8",
			p.Qty, l.FullQty, l.Gold, l.Slots, want, full.Best.Qty, gold)
	}
	if !reflect.DeepEqual(l.CapacityReasons, []string{"gold"}) || capped.Rejected != nil {
		t.Errorf("capacity_reasons = %v rejected = %v, want [gold] and no rejection", l.CapacityReasons, capped.Rejected)
	}
	if p.FillH == nil || *p.FillH > *full.Best.FillH || p.SlotHours > full.Best.SlotHours ||
		p.EBought > full.Best.EBought || !closeTo(p.Score, p.EProfit/p.SlotHours) {
		t.Errorf("placed %+v, want the smaller order's own fill time and Slot time, no more than the proposal's %+v", p, full.Best)
	}
	if p.FillH != nil && *p.FillH == *full.Best.FillH && p.SlotHours == full.Best.SlotHours {
		t.Errorf("placed order is charged the proposal's whole fill time %vh; it was not re-read at %d units", *p.FillH, p.Qty)
	}

	broke := decode(run(withGold(args, int64(full.Best.Buy)-1), "--experiment", "live-rerank", "--json").Stdout)
	if l := broke.LiveAllocation; l == nil || l.Placed != nil || !reflect.DeepEqual(l.CapacityReasons, []string{"gold"}) {
		t.Errorf("one gp short of a unit: live_allocation = %+v, want nothing placed for gold", l)
	}

	human := run(withGold(args, gold), "--experiment", "live-rerank").Stdout
	for _, want := range []string{
		"Experiment: live-rerank\n",
		fmt.Sprintf("Live allocation: gold %s, Slots 8, Buy limit ", commaGP(gold)),
		fmt.Sprintf("  placed:      qty %d of %d  (Capacity reasons: gold)\n", p.Qty, l.FullQty),
		fmt.Sprintf("slot-hours %.2fh", p.SlotHours),
	} {
		if !strings.Contains(human, want) {
			t.Errorf("live-rerank explain report does not contain %q:\n%s", want, human)
		}
	}
}

// commaGP formats n with thousands separators, as the report does.
func commaGP(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// liveRerankDecisions mirrors the rows of `flip backtest --decisions --json`
// that the experiment's Capacity account adds to.
type liveRerankDecisions struct {
	Decisions []struct {
		TS    int64 `json:"ts"`
		Items []struct {
			ItemID          int64    `json:"item_id"`
			Evaluation      string   `json:"evaluation"`
			Allocation      string   `json:"allocation"`
			CapacityReasons []string `json:"capacity_reasons"`
			Plan            *struct {
				Pick      int     `json:"pick"`
				FullQty   int     `json:"full_qty"`
				Qty       int     `json:"qty"`
				EProfit   float64 `json:"e_profit"`
				SlotHours float64 `json:"slot_hours"`
				Score     float64 `json:"score"`
			} `json:"plan"`
			Outcome *struct {
				Buy int `json:"buy"`
				Qty int `json:"qty"`
			} `json:"outcome"`
		} `json:"items"`
	} `json:"decisions"`
}

// The clock fixture's first decision from 50,000,000 gold and three Slots:
// the Bond's proposal of 15 does not fit, so live-rerank re-reads it at the
// 4 the gold allows, and at that size it ranks first.
const (
	liveRerankBond    = int64(13190)
	liveRerankContext = `{"gold": 50000000, "slots": 3}`
)

// TestBacktestLiveRerankExperiment: a DB replay under live-rerank names the
// experiment, and every decision exports its Capacity account: each
// allocated row carries its pick order and the plan at the size placed,
// with a Capacity reason exactly when that size is below the proposal; each
// quoted, eligible row left out names what left it out; no rejected row
// names one. The first decision spends within the context's gold and
// Slots. The control exports none of it.
func TestBacktestLiveRerankExperiment(t *testing.T) {
	t.Parallel()
	w, fw := clockWorkdir(t)
	path := writePersonalContext(t, w, "personal.json", liveRerankContext)
	args := append(append([]string{}, holdingsSchedule...), "--decisions", "--personal-context", path)
	run := func(extra ...string) string {
		return w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(append([]string{}, args...), extra...)...).Stdout
	}

	control := run("--json")
	if strings.Contains(control, `"capacity_reasons"`) || strings.Contains(control, `"plan"`) {
		t.Errorf("control replay exports a Capacity account:\n%s", control)
	}
	if text := run(); strings.Contains(text, "capacity_reasons=") || strings.Contains(text, " pick=") {
		t.Errorf("control text report shows a Capacity account:\n%s", text)
	}

	stdout := run("--experiment", "live-rerank", "--json")
	if exp, _ := decodeExperiment(t, stdout); !reflect.DeepEqual(exp, liveRerankIdentity) {
		t.Errorf("identity = %+v, want %+v", exp, liveRerankIdentity)
	}
	var got liveRerankDecisions
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Decisions) == 0 {
		t.Fatal("no decisions exported")
	}
	capacityRows := 0
	for di, d := range got.Decisions {
		picks := map[int]bool{}
		var spent int64
		for _, row := range d.Items {
			capacityRows += len(row.CapacityReasons)
			if row.Evaluation != "quoted" || row.Allocation == "ineligible" {
				if row.CapacityReasons != nil || row.Plan != nil {
					t.Errorf("decision %d item %d (%s/%s): capacity %v plan %+v", d.TS, row.ItemID, row.Evaluation,
						row.Allocation, row.CapacityReasons, row.Plan)
				}
				continue
			}
			if row.Allocation != "allocated" {
				if row.Plan != nil || len(row.CapacityReasons) == 0 {
					t.Errorf("decision %d item %d: left out with plan %+v and Capacity reasons %v", d.TS, row.ItemID, row.Plan, row.CapacityReasons)
				}
				continue
			}
			p, o := row.Plan, row.Outcome
			if p == nil || o == nil {
				t.Errorf("decision %d item %d: allocated with plan %+v outcome %+v", d.TS, row.ItemID, p, o)
				continue
			}
			if picks[p.Pick] || p.Pick < 1 || p.Qty != o.Qty || p.Qty < 1 || p.Qty > p.FullQty || !closeTo(p.Score, p.EProfit/p.SlotHours) {
				t.Errorf("decision %d item %d: plan %+v outcome qty %d", d.TS, row.ItemID, p, o.Qty)
			}
			if (p.Qty < p.FullQty) != (len(row.CapacityReasons) > 0) {
				t.Errorf("decision %d item %d: placed %d of %d with Capacity reasons %v", d.TS, row.ItemID, p.Qty, p.FullQty, row.CapacityReasons)
			}
			picks[p.Pick] = true
			spent += int64(o.Buy) * int64(o.Qty)
		}
		if di == 0 && (len(picks) > 3 || spent > 50_000_000) {
			t.Errorf("first decision: %d picks spending %d, want at most 3 within 50,000,000", len(picks), spent)
		}
	}
	if capacityRows == 0 {
		t.Fatal("no Personal constraint binds anywhere, so the replay proves nothing")
	}

	text := run("--experiment", "live-rerank")
	for _, want := range []string{
		"Experiment: live-rerank",
		fmt.Sprintf("item=%d admission=admitted ", liveRerankBond),
		"allocation=allocated capacity_reasons=gold pick=1 qty=4/15 ",
		"allocation=not-allocated capacity_reasons=slots",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("live-rerank text report lacks %q:\n%s", want, text)
		}
	}
}
