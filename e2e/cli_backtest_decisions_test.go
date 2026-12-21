package e2e

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

type backtestJSONWindow struct {
	Expected  int    `json:"expected"`
	Collected int    `json:"collected"`
	ItemRows  int    `json:"item_rows"`
	Coverage  string `json:"coverage"`
}

type backtestJSONDecisionItem struct {
	ItemID           int64  `json:"item_id"`
	Admission        string `json:"admission"`
	AdmissionReason  string `json:"admission_reason"`
	Rank             int    `json:"rank"`
	Evaluation       string `json:"evaluation"`
	EvaluationReason string `json:"evaluation_reason"`
	Allocation       string `json:"allocation"`
	Outcome          *struct {
		Status    string             `json:"status"`
		Evidence  string             `json:"evidence"`
		Bought    int                `json:"bought"`
		BuyWindow backtestJSONWindow `json:"buy_window"`
	} `json:"outcome"`
}

type backtestJSONDecision struct {
	TS        int64                       `json:"ts"`
	Epoch     int64                       `json:"epoch"`
	Admitted  int                         `json:"admitted"`
	Allocated int                         `json:"allocated"`
	Items     *[]backtestJSONDecisionItem `json:"items"`
}

type backtestDecisionsReport struct {
	Outcomes *struct {
		Basis    string `json:"basis"`
		Selected int    `json:"selected"`
		Complete int    `json:"complete"`
		Bounded  int    `json:"bounded"`
		NoFill   int    `json:"no_fill"`
		Unknown  int    `json:"unknown"`
	} `json:"outcomes"`
	Decisions []backtestJSONDecision `json:"decisions"`
	Trace     []struct {
		CycleTS  int64  `json:"CycleTS"`
		ItemID   int64  `json:"ItemID"`
		Status   string `json:"Status"`
		Evidence string `json:"Evidence"`
	} `json:"Trace"`
}

// The decision-export market: one lone Fire rune row at the origin, nothing
// for 30 hours, then dense trading through hour 80. Fire, Air and Earth
// runes trade 300 a side, Mind rune 50, and an item absent from the fake
// mapping 5,000. Air rune quotes no spread, so it cannot clear the profit
// floor.
const (
	decisionsBase     int64 = 500_100 * 3600
	decisionsUnmapped       = 999_999
)

var decisionsVolumes = map[int]int64{554: 300, 556: 300, 557: 300, 558: 50, decisionsUnmapped: 5000}

func decisionsMarket(drop func(ts int64, itemID int) bool) []harness.FiveMinuteRow {
	one := int64(1000)
	rows := []harness.FiveMinuteRow{{TS: decisionsBase, ItemID: 554, AvgHighPrice: &one, AvgLowPrice: &one,
		HighPriceVolume: 1, LowPriceVolume: 1}}
	for b := int64(30 * 12); b < 80*12; b++ {
		ts := decisionsBase + b*300
		for k, id := range []int{554, 556, 557, 558, decisionsUnmapped} {
			if drop != nil && drop(ts, id) {
				continue
			}
			wave := 25 * math.Sin(2*math.Pi*float64(b)/float64(5+k))
			low := int64(1000*(k+1)) + int64(wave)
			high := low + 90
			if id == 556 {
				high = low
			}
			rows = append(rows, harness.FiveMinuteRow{TS: ts, ItemID: id, AvgHighPrice: &high, AvgLowPrice: &low,
				HighPriceVolume: decisionsVolumes[id], LowPriceVolume: decisionsVolumes[id]})
		}
	}
	return rows
}

// TestBacktestDecisionExport: a controlled DB replay with --decisions
// exports one record per decision, including one whose trailing window had
// no volume at all, and labels each allocated Offer's outcome from
// collection coverage. The Offer whose item went quiet while the others
// traded is a no-fill; the one whose window the whole collector missed is
// unknown. Neither decision disappears.
func TestBacktestDecisionExport(t *testing.T) {
	t.Parallel()
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	minProfit := int64(100)
	minMargin := 0.0
	now := float64(decisionsBase + 81*3600)
	empty, quiet, outage := decisionsBase+26*3600, decisionsBase+60*3600, decisionsBase+62*3600
	decisionTS := []string{strconv.FormatInt(empty, 10), strconv.FormatInt(quiet, 10),
		strconv.FormatInt(outage, 10), strconv.FormatInt(decisionsBase+64*3600, 10)}
	args := []string{"backtest", "--source", "db", "--top-n", "4", "--decisions", "--trace",
		"--decision-ts", strings.Join(decisionTS, ","), "--cutoff-ts", strconv.FormatInt(decisionsBase+70*3600, 10)}

	replay := func(drop func(ts int64, itemID int) bool, extra ...string) (*harness.Workdir, harness.Result) {
		w := harness.NewWorkdir(t)
		w.WriteConfig(t, harness.Config{MinProfitPerSlot: &minProfit, MinNetMargin: &minMargin,
			TradeHorizonMinutes: []int{120}})
		w.SeedMarket(t, decisionsMarket(drop))
		return w, w.MustRun(t, fw.BaseURL(), now, append(args, extra...)...)
	}
	decode := func(res harness.Result) backtestDecisionsReport {
		var got backtestDecisionsReport
		if err := json.Unmarshal([]byte(res.Stdout), &got); err != nil {
			t.Fatalf("backtest --decisions --json: invalid JSON: %v\n%s", err, res.Stdout)
		}
		return got
	}

	_, baseRes := replay(nil, "--json")
	base := decode(baseRes)
	var silenced int64
	for _, d := range base.Decisions {
		if d.TS == quiet && d.Items != nil {
			for _, row := range *d.Items {
				if row.Allocation == "allocated" {
					silenced = row.ItemID
					break
				}
			}
		}
	}
	if silenced == 0 {
		t.Fatalf("nothing was allocated at %d, so there is no Offer to silence:\n%s", quiet, baseRes.Stdout)
	}

	// The silenced item stops trading for the quiet decision's buy window
	// while the others carry on; then the whole collector is absent for the
	// outage decision's.
	drop := func(ts int64, itemID int) bool {
		return (int64(itemID) == silenced && ts > quiet && ts <= quiet+3600) || (ts > outage && ts <= outage+3600)
	}
	w, res := replay(drop, "--json")
	got := decode(res)

	if len(got.Decisions) != len(decisionTS) {
		t.Fatalf("exported %d decisions, want %d:\n%s", len(got.Decisions), len(decisionTS), res.Stdout)
	}
	first := got.Decisions[0]
	if first.TS != empty || first.Items == nil || len(*first.Items) != 0 || first.Admitted != 0 || first.Allocated != 0 {
		t.Errorf("the decision with no trailing volume must export as an empty epoch, got %+v", first)
	}

	seen := map[string]bool{}
	var quietRow, outageRow *backtestJSONDecisionItem
	for _, d := range got.Decisions[1:] {
		for i, row := range *d.Items {
			switch {
			case row.ItemID == decisionsUnmapped && row.Admission == "rejected" && row.AdmissionReason == "not-in-mapping" && row.Rank == 1:
				seen["rejected"] = true
			case row.ItemID == 558 && row.Admission == "truncated" && row.AdmissionReason == "top-n" && row.Rank == 5:
				seen["truncated"] = true
			case row.ItemID == 556 && row.Admission == "admitted" && row.Evaluation == "rejected" && row.EvaluationReason != "":
				seen["evaluation-rejected"] = true
			case row.Allocation == "allocated" && row.Outcome != nil:
				seen["allocated"] = true
				if d.TS == quiet && row.ItemID == silenced {
					quietRow = &(*d.Items)[i]
				}
				if d.TS == outage && outageRow == nil {
					outageRow = &(*d.Items)[i]
				}
			}
		}
	}
	for _, want := range []string{"rejected", "truncated", "evaluation-rejected", "allocated"} {
		if !seen[want] {
			t.Errorf("the export has no %s row:\n%s", want, res.Stdout)
		}
	}

	if quietRow == nil {
		t.Fatalf("item %d is no longer allocated at %d once its future went quiet:\n%s", silenced, quiet, res.Stdout)
	}
	if o := quietRow.Outcome; o.Status != "no-fill" || o.Evidence != "complete" || o.Bought != 0 ||
		o.BuyWindow != (backtestJSONWindow{Expected: 12, Collected: 12, ItemRows: 0, Coverage: "complete"}) {
		t.Errorf("quiet item outcome = %+v, want a no-fill over a fully collected window", *o)
	}
	if outageRow == nil {
		t.Fatalf("nothing allocated at %d, so the outage labels nothing:\n%s", outage, res.Stdout)
	}
	if o := outageRow.Outcome; o.Status != "unknown" || o.Evidence != "bounded" ||
		o.BuyWindow != (backtestJSONWindow{Expected: 12, Collected: 0, ItemRows: 0, Coverage: "missing"}) {
		t.Errorf("outage outcome = %+v, want unknown with missing coverage", *o)
	}

	traced := map[string]bool{}
	for _, l := range got.Trace {
		if l.CycleTS == quiet && l.ItemID == silenced {
			traced[l.Status+"/"+l.Evidence] = true
		}
		if l.CycleTS == outage {
			traced[l.Status+"/"+l.Evidence] = true
		}
	}
	if !traced["no-fill/complete"] || !traced["unknown/bounded"] {
		t.Errorf("trace lacks the no-fill and unknown labels: %+v", got.Trace)
	}
	if o := got.Outcomes; o == nil || o.NoFill == 0 || o.Unknown == 0 || o.Complete+o.Bounded != o.Selected ||
		!strings.Contains(o.Basis, "cannot tell a collector outage") {
		t.Errorf("outcome summary = %+v, want no-fills and unknowns and the coverage basis", o)
	}

	text := w.MustRun(t, fw.BaseURL(), now, args...).Stdout
	for _, want := range []string{
		"Outcome evidence: ",
		"Coverage: market.db keeps no collection log",
		"decision ts=" + decisionTS[0] + " epoch=" + decisionTS[0] + " admitted=0 allocated=0 items=0",
		"decision ts=" + strconv.FormatInt(outage, 10) + " item=" + strconv.FormatInt(outageRow.ItemID, 10) +
			" admission=admitted",
		"status=unknown evidence=bounded",
		"status=no-fill evidence=complete",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text report lacks %q:\n%s", want, text)
		}
	}

	refused := w.Run(t, fw.BaseURL(), now, "backtest", "--source", "api", "--decisions")
	if refused.ExitCode != 1 || !strings.Contains(refused.Stderr, "--decisions requires --source db") {
		t.Errorf("--decisions on the API source: exit %d stderr %q, want a usage refusal", refused.ExitCode, refused.Stderr)
	}
}
