package backtest

import (
	"context"
	"math"
	"reflect"
	"sort"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
)

// runPopulation replays the clock fixture on the legacy grid -- the plain
// invocation, which is where the guards that read rows after a decision
// used to live -- with the decision export on.
func runPopulation(t *testing.T, path string) *Result {
	t.Helper()
	res, err := Run(context.Background(), clockCfg(t, path, 1, 1), Options{
		Source: SourceDB, TopN: 3, RankByScore: true, Trace: true, ExportDecisions: true,
	})
	if err != nil {
		t.Fatalf("legacy DB replay: %v", err)
	}
	return res
}

// selectionsThrough is every exported decision at or before ts with the
// outcomes stripped: what each decision admitted, rejected, quoted and
// allocated, which is all a decision itself chose.
func selectionsThrough(res *Result, ts int64) []DecisionRecord {
	var out []DecisionRecord
	for _, d := range res.Decisions {
		if d.TS > ts {
			continue
		}
		items := make([]DecisionItem, len(d.Items))
		for i, row := range d.Items {
			row.Outcome, row.trade = nil, nil
			items[i] = row
		}
		d.Items = items
		out = append(out, d)
	}
	return out
}

// exportedRow finds one item's row at one decision.
func exportedRow(t *testing.T, res *Result, ts, itemID int64) DecisionItem {
	t.Helper()
	for _, d := range res.Decisions {
		if d.TS != ts {
			continue
		}
		for _, row := range d.Items {
			if row.ItemID == itemID {
				return row
			}
		}
	}
	t.Fatalf("decision %d exported no row for item %d: %+v", ts, itemID, res.Decisions)
	return DecisionItem{}
}

// allocatedAt is the first item allocated at decision ts, or zero.
func allocatedAt(res *Result, ts int64) int64 {
	for _, d := range res.Decisions {
		if d.TS != ts {
			continue
		}
		for _, row := range d.Items {
			if row.Allocation == "allocated" {
				return row.ItemID
			}
		}
	}
	return 0
}

// TestDBReplayKeepsCandidateWhoseFutureChanges: on the default legacy grid,
// a selected item's later activity -- repriced, or gone entirely -- cannot
// change what any decision through the pivot admitted, quoted or allocated.
// Removing every later row turns that item's Offer into a no-fill measured
// over a fully collected window, rather than deleting the decision.
//
// All three stores lack the item's row AT the pivot: a fill stamped at a
// decision settles before it, so that row is not strictly in its future.
// That is also why the pivot is the first decision: at a later one the row
// may settle the sale that made the item eligible again.
func TestDBReplayKeepsCandidateWhoseFutureChanges(t *testing.T) {
	serveClockMapping(t)
	full := runPopulation(t, seedClockStore(t, nil))
	if len(full.Decisions) < 6 {
		t.Fatalf("legacy replay exported %d decisions, too few to pick a pivot", len(full.Decisions))
	}
	pivot := full.Decisions[0].TS
	item := allocatedAt(full, pivot)
	if item == 0 {
		t.Fatal("the pivot decision allocated nothing, so there is nothing to protect")
	}

	gap := runPopulation(t, seedClockStore(t, func(r *clockRow) bool {
		return r.itemID != item || r.ts != pivot
	}))
	repriced := runPopulation(t, seedClockStore(t, func(r *clockRow) bool {
		if r.itemID == item && r.ts > pivot {
			r.low, r.high, r.volume = r.low/2, r.low/2+5, 5
		}
		return r.itemID != item || r.ts != pivot
	}))
	silent := runPopulation(t, seedClockStore(t, func(r *clockRow) bool {
		return r.itemID != item || r.ts < pivot
	}))

	if exportedRow(t, gap, pivot, item).Allocation != "allocated" {
		t.Fatalf("item %d is not allocated at the pivot even with its later rows, so the fixture proves nothing", item)
	}
	before := selectionsThrough(gap, pivot)
	for name, res := range map[string]*Result{"repriced": repriced, "silent": silent} {
		if got := selectionsThrough(res, pivot); !reflect.DeepEqual(got, before) {
			t.Errorf("%s: later activity of item %d changed decisions through %d:\nwith  %+v\nafter %+v", name, item, pivot, before, got)
		}
		if got, want := decisionsThrough(res, pivot), decisionsThrough(gap, pivot); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: later activity changed the traced selections through %d:\nwith  %+v\nafter %+v", name, pivot, want, got)
		}
	}
	if reflect.DeepEqual(gap.Trace, silent.Trace) {
		t.Fatal("removing the item's future changed no outcome, so it never reached the replay")
	}

	row := exportedRow(t, silent, pivot, item)
	if row.Outcome == nil {
		t.Fatalf("the silenced item's allocated row has no outcome: %+v", row)
	}
	o := row.Outcome
	if o.Status != "no-fill" || o.Evidence != EvidenceComplete || o.Bought != 0 {
		t.Errorf("silenced outcome = %s/%s bought %d, want a no-fill on complete evidence", o.Status, o.Evidence, o.Bought)
	}
	if w := o.BuyWindow; w.Expected != 12 || w.Collected != 12 || w.ItemRows != 0 || w.Coverage != "complete" {
		t.Errorf("silenced buy window = %+v, want 12 collected timestamps and no item rows", w)
	}
}

// TestDBReplaySeparatesCollectorOutageFromInactivity: the same selected
// Offer, once with its item quiet while the others trade and once with the
// whole collector absent for its buy window. The first is a no-fill on
// complete evidence; the second is unknown, its window reported as missing
// coverage. Both decisions stay in the export with their outcome.
func TestDBReplaySeparatesCollectorOutageFromInactivity(t *testing.T) {
	serveClockMapping(t)
	full := runPopulation(t, seedClockStore(t, nil))
	pivot := full.Decisions[4].TS
	item := allocatedAt(full, pivot)
	if item == 0 {
		t.Fatal("the pivot decision allocated nothing, so there is nothing to label")
	}
	inWindow := func(r *clockRow) bool { return r.ts > pivot && r.ts <= pivot+3600 }

	inactive := runPopulation(t, seedClockStore(t, func(r *clockRow) bool {
		return r.itemID != item || !inWindow(r)
	}))
	outage := runPopulation(t, seedClockStore(t, func(r *clockRow) bool {
		return !inWindow(r)
	}))

	quiet := exportedRow(t, inactive, pivot, item)
	absent := exportedRow(t, outage, pivot, item)
	for name, row := range map[string]DecisionItem{"inactive": quiet, "outage": absent} {
		if row.Allocation != "allocated" || row.Outcome == nil {
			t.Fatalf("%s: item %d is not an allocated row with an outcome at %d: %+v", name, item, pivot, row)
		}
	}
	if o := quiet.Outcome; o.Status != "no-fill" || o.Evidence != EvidenceComplete ||
		o.BuyWindow.Collected != o.BuyWindow.Expected || o.BuyWindow.ItemRows != 0 {
		t.Errorf("inactive item: %s/%s window %+v, want a no-fill with every timestamp collected", o.Status, o.Evidence, o.BuyWindow)
	}
	if o := absent.Outcome; o.Status != "unknown" || o.Evidence != EvidenceBounded ||
		o.BuyWindow.Collected != 0 || o.BuyWindow.Expected != 12 || o.BuyWindow.Coverage != "missing" {
		t.Errorf("collector outage: %s/%s window %+v, want unknown with missing coverage", o.Status, o.Evidence, o.BuyWindow)
	}

	if inactive.Outcomes == nil || outage.Outcomes == nil {
		t.Fatal("a DB replay must report its outcome evidence summary")
	}
	if inactive.Outcomes.NoFill == 0 || inactive.Outcomes.Unknown != 0 {
		t.Errorf("inactive summary = %+v, want no-fills and no unknowns", *inactive.Outcomes)
	}
	if outage.Outcomes.Unknown == 0 || outage.Outcomes.Bounded < outage.Outcomes.Unknown {
		t.Errorf("outage summary = %+v, want unknowns counted inside bounded", *outage.Outcomes)
	}
	for _, s := range []*OutcomeSummary{inactive.Outcomes, outage.Outcomes} {
		if s.Complete+s.Bounded != s.Selected || s.Basis != CoverageBasis {
			t.Errorf("summary %+v does not partition its selections or omits the coverage basis", *s)
		}
	}
	for _, l := range outage.Trace {
		if l.CycleTS == pivot && l.ItemID == item && (l.Status != "unknown" || l.Evidence != EvidenceBounded) {
			t.Errorf("outage trace line = %s/%s, want unknown/bounded", l.Status, l.Evidence)
		}
	}
}

// seedExportStore is the decision-export fixture: one lone row at hour 0,
// nothing until hour 30, then dense trading through hour 80 for items 1-3
// (mapped), 5 (unmapped, the heaviest volume) and 4 (mapped, the lightest).
// Item 2 never quotes a spread, so it cannot clear the profit floor.
func seedExportStore(t *testing.T) string {
	t.Helper()
	st, path := newTestStore(t)
	one := int64(1000)
	if _, err := st.InsertWindow(clockBase, map[int64]store.Row{
		1: {AvgHighPrice: &one, AvgLowPrice: &one, HighPriceVolume: 1, LowPriceVolume: 1},
	}); err != nil {
		t.Fatal(err)
	}
	volumes := map[int64]int64{1: 300, 2: 300, 3: 300, 4: 50, 5: 5000}
	for b := int64(30 * 12); b < 80*12; b++ {
		window := map[int64]store.Row{}
		for id, vol := range volumes {
			wave := 25 * math.Sin(2*math.Pi*float64(b)/float64(4+id))
			low := 1000*id + int64(wave)
			high := low + 90
			if id == 2 {
				high = low
			}
			window[id] = store.Row{AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: vol, LowPriceVolume: vol}
		}
		if _, err := st.InsertWindow(clockBase+b*bucketSeconds5m, window); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestDecisionExportCoversEveryDisposition: the export carries one record
// per decision -- including one whose trailing window held no volume at all
// -- and its rows name every way an item leaves the pipeline: rejected at
// admission with a reason, truncated by top-N, rejected at evaluation,
// quoted but not allocated, and allocated with an outcome.
func TestDecisionExportCoversEveryDisposition(t *testing.T) {
	serveClockMapping(t)
	empty := clockBase + 26*3600
	sched := &Schedule{Decisions: []int64{empty, clockBase + 60*3600, clockBase + 62*3600, clockBase + 64*3600},
		CutoffTS: clockBase + 70*3600}
	cfg := clockCfg(t, seedExportStore(t), 1, 1)
	cfg.NSlots = 1
	res, err := Run(context.Background(), cfg, Options{
		Source: SourceDB, TopN: 4, RankByScore: true, Schedule: sched, ExportDecisions: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Decisions) != len(sched.Decisions) {
		t.Fatalf("exported %d decisions, want one per scheduled decision (%d)", len(res.Decisions), len(sched.Decisions))
	}
	first := res.Decisions[0]
	if first.TS != empty || first.Epoch != floorToHour(empty) || first.Admitted != 0 || first.Allocated != 0 ||
		first.Items == nil || len(first.Items) != 0 {
		t.Errorf("empty decision = %+v, want an exported record with no items", first)
	}

	seen := map[string]bool{}
	for _, d := range res.Decisions[1:] {
		admitted, allocated := 0, 0
		for _, row := range d.Items {
			switch {
			case row.ItemID == 5:
				if row.Admission != AdmissionRejected || row.AdmissionReason != ReasonNotInMapping || row.Rank != 1 {
					t.Errorf("decision %d: unmapped item row = %+v, want rejected not-in-mapping at rank 1", d.TS, row)
				}
				seen["admission-rejected"] = true
			case row.ItemID == 4:
				if row.Admission != AdmissionTruncated || row.AdmissionReason != ReasonTopN || row.Rank != 5 {
					t.Errorf("decision %d: lightest item row = %+v, want truncated by top-n at rank 5", d.TS, row)
				}
				seen["truncated"] = true
			case row.ItemID == 2:
				if row.Admission != AdmissionAdmitted || row.Evaluation != "rejected" || row.EvaluationReason == "" {
					t.Errorf("decision %d: spreadless item row = %+v, want admitted then rejected with a reason", d.TS, row)
				}
				seen["evaluation-rejected"] = true
			}
			if row.Admission == AdmissionAdmitted {
				admitted++
			}
			switch row.Allocation {
			case "allocated":
				allocated++
				seen["allocated"] = true
				if row.Outcome == nil || row.Outcome.Status == "" || row.Outcome.Evidence == "" {
					t.Errorf("decision %d: allocated row %+v has no labelled outcome", d.TS, row)
				}
			case "not-allocated":
				seen["not-allocated"] = true
				if row.Evaluation != "quoted" || row.Outcome != nil {
					t.Errorf("decision %d: not-allocated row %+v must be quoted and have no outcome", d.TS, row)
				}
			}
		}
		if d.Admitted != admitted || d.Allocated != allocated {
			t.Errorf("decision %d counts %d/%d disagree with its rows %d/%d", d.TS, d.Admitted, d.Allocated, admitted, allocated)
		}
	}
	for _, want := range []string{"admission-rejected", "truncated", "evaluation-rejected", "allocated", "not-allocated"} {
		if !seen[want] {
			t.Errorf("no exported row is %s, so the fixture does not exercise it: %+v", want, res.Decisions)
		}
	}
}

// TestPrefilterDecisionExportNamesTheFirstFailedCut: a prefilter decision's
// admission rows are derived from each item's audit in pipeline order.
func TestPrefilterDecisionExportNamesTheFirstFailedCut(t *testing.T) {
	cases := []struct {
		name     string
		audit    evaluate.PrefilterAudit
		admitted bool
		want     DecisionItem
	}{
		{"structural", evaluate.PrefilterAudit{StructuralReason: "members"}, false,
			DecisionItem{Admission: AdmissionRejected, AdmissionReason: "members"}},
		{"gate", evaluate.PrefilterAudit{}, false,
			DecisionItem{Admission: AdmissionRejected, AdmissionReason: "prefilter"}},
		{"max items", evaluate.PrefilterAudit{PreMaxRank: 9}, false,
			DecisionItem{Admission: AdmissionTruncated, AdmissionReason: ReasonMaxPrefilterItems, Rank: 9}},
		{"top-n", evaluate.PrefilterAudit{PreMaxRank: 3, MaxAdmitted: true}, false,
			DecisionItem{Admission: AdmissionTruncated, AdmissionReason: ReasonTopN, Rank: 3}},
		{"admitted", evaluate.PrefilterAudit{PreMaxRank: 1, MaxAdmitted: true}, true,
			DecisionItem{Admission: AdmissionAdmitted, Rank: 1}},
	}
	for _, c := range cases {
		got := prefilterDecisionItem(c.audit, c.admitted)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

// seedPrefilterExportStore is the prefilter-export fixture: dense 5m
// buckets, shaped like the clock fixture's, for mapped items 1-3 across the
// 168h admission warm-up and a few hours more, with heavier volume for the
// higher id so edge flow ranks 3, 2, 1. Mapped item 4 has no history, so it
// is not a candidate at all.
func seedPrefilterExportStore(t *testing.T) string {
	t.Helper()
	st, path := newTestStore(t)
	const first = int64(1500 * 3600)
	for b := int64(0); b < 174*12; b++ {
		window := map[int64]store.Row{}
		for id := int64(1); id <= 3; id++ {
			wave := 25 * math.Sin(2*math.Pi*float64(b)/float64(4+id))
			low := 1000*id + int64(wave)
			high := low + 90
			vol := 300 * id
			window[id] = store.Row{AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: vol, LowPriceVolume: vol}
		}
		if _, err := st.InsertWindow(first+b*bucketSeconds5m, window); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestPrefilterDecisionExportMarksExactlyTheScheduledItemsAdmitted: the rows
// a prefilter replay exports must mark as admitted exactly the items the
// admission schedule hands the replay at that epoch, because the replay
// attaches evaluation, allocation and outcome to those rows alone. An
// admitted item with no row would be evaluated and possibly allocated
// without the record counting it.
func TestPrefilterDecisionExportMarksExactlyTheScheduledItemsAdmitted(t *testing.T) {
	serveClockMapping(t)
	path := seedPrefilterExportStore(t)
	const topN = 2
	res, err := Run(context.Background(), clockCfg(t, path, 1, 1), Options{
		Source: SourceDB, Universe: UniversePrefilter, TopN: topN, RankByScore: true,
		Trace: true, ExportDecisions: true,
	})
	if err != nil {
		t.Fatalf("prefilter replay: %v", err)
	}
	if res.Admission == nil || res.UniverseSHA256 == nil || len(res.Decisions) == 0 {
		t.Fatalf("prefilter replay reported no admission or decisions: %+v", res)
	}

	var epochs []int64
	schedule := map[int64][]int64{}
	truncated, allocatedRows := false, 0
	for _, d := range res.Decisions {
		if d.Epoch != floorToHour(d.TS) {
			t.Errorf("decision %d: epoch = %d, want %d", d.TS, d.Epoch, floorToHour(d.TS))
		}
		if _, seen := schedule[d.Epoch]; !seen {
			epochs = append(epochs, d.Epoch)
			schedule[d.Epoch] = []int64{}
		}
		admitted, allocated := 0, 0
		for _, row := range d.Items {
			if row.ItemID == 4 {
				t.Errorf("decision %d: item 4 has no history yet is exported: %+v", d.TS, row)
			}
			if row.Admission == AdmissionTruncated && row.AdmissionReason == ReasonTopN && row.Rank > topN {
				truncated = true
			}
			if row.Admission != AdmissionAdmitted {
				continue
			}
			admitted++
			schedule[d.Epoch] = append(schedule[d.Epoch], row.ItemID)
			if row.Evaluation == "" {
				t.Errorf("decision %d: admitted row %+v was never evaluated", d.TS, row)
			}
			if row.Allocation == "allocated" {
				allocated++
			}
		}
		allocatedRows += allocated
		if d.Admitted != admitted || d.Allocated != allocated {
			t.Errorf("decision %d counts %d/%d disagree with its rows %d/%d", d.TS, d.Admitted, d.Allocated, admitted, allocated)
		}
		if admitted > topN {
			t.Errorf("decision %d admitted %d items, over top-n %d", d.TS, admitted, topN)
		}
	}
	if !truncated {
		t.Errorf("no row was truncated by top-n beyond rank %d, so the fixture does not exercise the cut", topN)
	}
	if allocatedRows == 0 {
		t.Error("no decision allocated anything, so the allocated counts were never compared with rows")
	}

	// The admitted rows, in rank order, must hash to the schedule the replay
	// itself reported, which covers membership and order at every epoch.
	if len(epochs) != res.Admission.Epochs {
		t.Fatalf("decisions cover %d epochs, the schedule has %d", len(epochs), res.Admission.Epochs)
	}
	sort.Slice(epochs, func(i, j int) bool { return epochs[i] < epochs[j] })
	if got := scheduleSHA256(epochs, schedule); got != *res.UniverseSHA256 {
		t.Errorf("admitted rows hash to %s, but the replay's admission schedule is %s", got, *res.UniverseSHA256)
	}
}

// TestPanelDecisionExportListsEachStatedItemOnce: an --item-ids replay
// exports the stated list, deduplicated and ascending, at every decision,
// rejecting an item that could not be loaded for loadDBItems' reason, with
// no admission epoch because the panel is the same at every decision.
func TestPanelDecisionExportListsEachStatedItemOnce(t *testing.T) {
	serveClockMapping(t)
	const a, b, unmapped = int64(1), int64(2), int64(9)
	res, err := Run(context.Background(), clockCfg(t, seedClockStore(t, nil), 1, 1), Options{
		Source: SourceDB, TopN: 3, RankByScore: true, ExportDecisions: true,
		ItemIDs: []int64{b, a, a, unmapped},
	})
	if err != nil {
		t.Fatalf("panel replay: %v", err)
	}
	if len(res.Decisions) == 0 {
		t.Fatal("panel replay exported no decisions")
	}
	for _, d := range res.Decisions {
		if d.Epoch != 0 {
			t.Errorf("decision %d: epoch = %d, want zero for a panel", d.TS, d.Epoch)
		}
		var ids []int64
		admitted := 0
		for _, row := range d.Items {
			ids = append(ids, row.ItemID)
			if row.ItemID == unmapped {
				if row.Admission != AdmissionRejected || row.AdmissionReason != ReasonNotInMapping {
					t.Errorf("decision %d: unmapped row = %+v, want rejected not-in-mapping", d.TS, row)
				}
				continue
			}
			if row.Admission != AdmissionAdmitted || row.Evaluation == "" {
				t.Errorf("decision %d: stated item row = %+v, want admitted and evaluated", d.TS, row)
			}
			admitted++
		}
		if want := []int64{a, b, unmapped}; !reflect.DeepEqual(ids, want) {
			t.Errorf("decision %d lists items %v, want %v", d.TS, ids, want)
		}
		if d.Admitted != admitted {
			t.Errorf("decision %d: admitted = %d, want %d", d.TS, d.Admitted, admitted)
		}
	}
}
