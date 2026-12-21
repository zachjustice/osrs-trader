package backtest

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
)

// clockBase is an hour-aligned origin for the controlled-clock fixture.
const clockBase = int64(1700 * 3600)

const clockHours = 48

// clockRow is one seeded 5m bucket, handed to a mutation hook before it is
// written so a test can change exactly the rows it claims to change.
type clockRow struct {
	ts, itemID        int64
	high, low, volume int64
}

// seedClockStore writes clockHours of dense 5m buckets for items 1..3: a
// slow oscillation with a spread wide enough that, at a low profit floor,
// the strategy actually places and resolves Offers. mutate, if non-nil, may
// rewrite any row; returning false drops it.
func seedClockStore(t *testing.T, mutate func(*clockRow) bool) string {
	t.Helper()
	return seedClockStoreHours(t, clockHours, mutate)
}

// seedClockStoreHours is seedClockStore over hours of buckets.
func seedClockStoreHours(t *testing.T, hours int64, mutate func(*clockRow) bool) string {
	t.Helper()
	st, path := newTestStore(t)
	for b := int64(0); b < hours*12; b++ {
		ts := clockBase + b*bucketSeconds5m
		window := map[int64]store.Row{}
		for id := int64(1); id <= 3; id++ {
			wave := 25 * math.Sin(2*math.Pi*float64(b)/float64(4+id))
			low := int64(1000*id) + int64(wave)
			row := clockRow{ts: ts, itemID: id, high: low + 90, low: low, volume: 300}
			if mutate != nil && !mutate(&row) {
				continue
			}
			high, lo := row.high, row.low
			window[id] = store.Row{AvgHighPrice: &high, AvgLowPrice: &lo,
				HighPriceVolume: row.volume, LowPriceVolume: row.volume}
		}
		if len(window) == 0 {
			continue
		}
		if _, err := st.InsertWindow(ts, window); err != nil {
			t.Fatalf("seed %d: %v", ts, err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// serveClockMapping fakes /mapping, the replay's only network read.
func serveClockMapping(t *testing.T) {
	t.Helper()
	serveClockMappingWithLimit(t, 5000)
}

// serveClockMappingWithLimit is serveClockMapping with every item's GE buy
// limit set to limit.
func serveClockMappingWithLimit(t *testing.T, limit int) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mapping" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `[{"id":1,"name":"one","limit":%[1]d,"members":false},`+
			`{"id":2,"name":"two","limit":%[1]d,"members":false},`+
			`{"id":3,"name":"three","limit":%[1]d,"members":false},`+
			`{"id":4,"name":"four","limit":%[1]d,"members":false}]`, limit)
	}))
	t.Cleanup(server.Close)
	t.Setenv("FLIP_API_BASE", server.URL)
}

func clockCfg(t *testing.T, path string, horizonH, sellH float64) *config.Config {
	t.Helper()
	cfg := testCfg(t, path)
	cfg.HorizonHours = horizonH
	cfg.SellWindowHours = sellH
	cfg.MinProfitPerSlot = 100
	cfg.MinNetMargin = 0
	return cfg
}

// clockSchedule decides hourly from 26h to 33h, with outcomes counted
// through 40h -- leaving 8h of collected data after the cutoff for the
// after-cutoff test to mutate.
func clockSchedule() *Schedule {
	return &Schedule{
		Every:    &ScheduleEvery{StartTS: clockBase + 26*3600, StepSeconds: 3600, Count: 8},
		CutoffTS: clockBase + 40*3600,
	}
}

func runClock(t *testing.T, cfg *config.Config, sched *Schedule) *Result {
	t.Helper()
	res, err := Run(context.Background(), cfg, Options{
		Source: SourceDB, TopN: 3, RankByScore: true, Trace: true, Schedule: sched,
	})
	if err != nil {
		t.Fatalf("controlled replay (H=%g S=%g): %v", cfg.HorizonHours, cfg.SellWindowHours, err)
	}
	return res
}

func TestScheduleResolveRejectsEachInvalidShape(t *testing.T) {
	const cutoff = int64(10_000)
	cases := []struct {
		name  string
		sched Schedule
		want  string
	}{
		{"both forms", Schedule{Decisions: []int64{1}, Every: &ScheduleEvery{StartTS: 1, StepSeconds: 1, Count: 1}, CutoffTS: cutoff}, "not both"},
		{"no decisions", Schedule{CutoffTS: cutoff}, "no decisions"},
		{"zero step", Schedule{Every: &ScheduleEvery{StartTS: 1, StepSeconds: 0, Count: 3}, CutoffTS: cutoff}, "step must be greater than zero"},
		{"negative step", Schedule{Every: &ScheduleEvery{StartTS: 9000, StepSeconds: -300, Count: 3}, CutoffTS: cutoff}, "step must be greater than zero, got -300s"},
		{"zero count", Schedule{Every: &ScheduleEvery{StartTS: 1, StepSeconds: 300, Count: 0}, CutoffTS: cutoff}, "count must be greater than zero"},
		{"duplicated", Schedule{Decisions: []int64{100, 200, 200, 300}, CutoffTS: cutoff}, "200 is duplicated"},
		{"unsorted", Schedule{Decisions: []int64{100, 300, 200}, CutoffTS: cutoff}, "must be ascending, but 200 (position 3) follows 300"},
		{"at cutoff", Schedule{Decisions: []int64{100, cutoff}, CutoffTS: cutoff}, "at or after the accounting cutoff"},
		{"after cutoff", Schedule{Every: &ScheduleEvery{StartTS: 9000, StepSeconds: 600, Count: 3}, CutoffTS: cutoff}, "decision 10200 is at or after the accounting cutoff 10000"},
	}
	seen := map[string]string{}
	for _, c := range cases {
		got, err := c.sched.Resolve()
		if err == nil {
			t.Errorf("%s: resolved to %v; an invalid schedule must be refused, not repaired", c.name, got)
			continue
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %q does not explain %q", c.name, err, c.want)
		}
		if prev, dup := seen[err.Error()]; dup {
			t.Errorf("%s and %s share one message %q; each shape needs its own", prev, c.name, err)
		}
		seen[err.Error()] = c.name
	}
}

func TestScheduleExplicitListAndGeneratorExportOneSchedule(t *testing.T) {
	path := seedClockStore(t, nil)
	serveClockMapping(t)
	cfg := clockCfg(t, path, 1, 1)

	generated := runClock(t, cfg, clockSchedule())
	explicit := runClock(t, cfg, &Schedule{Decisions: generated.Clock.Decisions, CutoffTS: generated.Clock.CutoffTS})

	if generated.Clock.Mode != ClockSchedule || len(generated.Clock.Decisions) != 8 {
		t.Fatalf("generated clock = %+v, want 8 scheduled decisions", generated.Clock)
	}
	if !reflect.DeepEqual(generated.Clock, explicit.Clock) {
		t.Errorf("feeding the exported schedule back changed the clock:\ngenerated %+v\nexplicit  %+v", generated.Clock, explicit.Clock)
	}
	if generated.StepHours != 1 || explicit.StepHours != 0 {
		t.Errorf("StepHours: generated %v explicit %v, want the declared 1h step and none for a list", generated.StepHours, explicit.StepHours)
	}
	if generated.Total != explicit.Total {
		t.Errorf("one schedule, two answers: generated Total %v explicit %v", generated.Total, explicit.Total)
	}
}

// TestControlledClockArmsShareDecisionsAndCutoff is the comparison this mode
// exists for: arms whose buy and sell windows differ act at the same times
// and are given the same time to resolve their Offers.
func TestControlledClockArmsShareDecisionsAndCutoff(t *testing.T) {
	path := seedClockStore(t, nil)
	serveClockMapping(t)
	sched := clockSchedule()

	short := runClock(t, clockCfg(t, path, 0.5, 0.5), sched)
	long := runClock(t, clockCfg(t, path, 3, 3), sched)

	if !short.HasBuyTouch && !long.HasBuyTouch {
		t.Fatal("neither arm placed an Offer, so the fixture compares nothing")
	}
	clockJSON := func(res *Result) string {
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		return string(doc["clock"])
	}
	if s, l := clockJSON(short), clockJSON(long); s != l {
		t.Errorf("arms report different clocks:\nshort %s\nlong  %s", s, l)
	}
	want, _ := sched.Resolve()
	for _, arm := range []struct {
		name string
		res  *Result
	}{{"short", short}, {"long", long}} {
		res := arm.res
		if !reflect.DeepEqual(res.Clock.Decisions, want) || res.Clock.CutoffTS != sched.CutoffTS {
			t.Errorf("%s arm moved its clock: %+v, want decisions %v cutoff %d", arm.name, res.Clock, want, sched.CutoffTS)
		}
		if res.Cycles != len(want) || res.StartTS != want[0] || res.EndTS != want[len(want)-1] || res.LastDecisionTS != want[len(want)-1] {
			t.Errorf("%s arm period = cycles %d start %d end %d last %d, want the schedule's", arm.name,
				res.Cycles, res.StartTS, res.EndTS, res.LastDecisionTS)
		}
		if res.MaxWindowTS > sched.CutoffTS {
			t.Errorf("%s arm read bucket %d past the cutoff %d", arm.name, res.MaxWindowTS, sched.CutoffTS)
		}
		if res.Boundary != nil && res.Boundary.TS != sched.CutoffTS {
			t.Errorf("%s arm's boundary %d is not the cutoff %d", arm.name, res.Boundary.TS, sched.CutoffTS)
		}
		for _, line := range res.Trace {
			if line.TerminalTS > sched.CutoffTS {
				t.Errorf("%s arm counted a trade ending at %d, after the cutoff", arm.name, line.TerminalTS)
			}
		}
	}
}

func TestLegacyReplayNamesItsClock(t *testing.T) {
	path := seedClockStore(t, nil)
	serveClockMapping(t)
	res, err := Run(context.Background(), clockCfg(t, path, 1, 1), Options{Source: SourceDB, TopN: 3, RankByScore: true})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Clock, Clock{Mode: ClockLegacyGrid}) {
		t.Errorf("legacy clock = %+v, want only the legacy-grid mode", res.Clock)
	}
	if res.StepHours != 1 {
		t.Errorf("legacy StepHours = %v, want the buy window", res.StepHours)
	}
}

// decisionView is what a decision chose, without what later became of it.
type decisionView struct {
	CycleTS                  int64
	ItemID                   int64
	Buy, Sell                int
	NetUnit, FullFlow, Score float64
}

func decisionsThrough(res *Result, ts int64) []decisionView {
	var out []decisionView
	for _, l := range res.Trace {
		if l.CycleTS <= ts {
			out = append(out, decisionView{l.CycleTS, l.ItemID, l.Buy, l.Sell, l.NetUnit, l.FullFlow, l.Score})
		}
	}
	return out
}

// TestControlledClockDecisionIgnoresLaterData rewrites every row after one
// decision -- prices and volumes, in the direction that would change the
// ranking if it leaked -- and requires that decision and every earlier one
// to admit, score and select exactly what they did before.
//
// The pivot is a decision that allocates: items 1 and 3 keep unsold units
// from the first decision, so only item 2 is eligible after it, and it is
// re-allocated at every other decision once its last trade sold out.
func TestControlledClockDecisionIgnoresLaterData(t *testing.T) {
	sched := clockSchedule()
	decisions, _ := sched.Resolve()
	pivot := decisions[4]

	basePath := seedClockStore(t, nil)
	laterPath := seedClockStore(t, func(r *clockRow) bool {
		if r.ts <= pivot {
			return true
		}
		switch r.itemID {
		case 2:
			r.low, r.high, r.volume = r.low/2, r.low/2+5, 5
		case 3:
			r.high, r.volume = r.low+600, 5000
		}
		return true
	})
	serveClockMapping(t)

	base := runClock(t, clockCfg(t, basePath, 1, 1), sched)
	later := runClock(t, clockCfg(t, laterPath, 1, 1), sched)

	before := decisionsThrough(base, pivot)
	if len(before) == 0 {
		t.Fatal("no decision through the pivot selected anything, so there is nothing to protect")
	}
	if got := decisionsThrough(later, pivot); !reflect.DeepEqual(got, before) {
		t.Errorf("data after %d changed what earlier decisions selected:\nbase  %+v\nlater %+v", pivot, before, got)
	}
	if reflect.DeepEqual(base.Trace, later.Trace) && base.Total == later.Total {
		t.Fatal("the mutation changed nothing at all, so it never reached the replay and proves nothing")
	}

	open := func(path string) *store.Store {
		st, err := store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		return st
	}
	baseSched, _, epochs, err := buildTopVolumeSchedule(open(basePath), floorToHour(decisions[0]), floorToHour(decisions[len(decisions)-1]), clockBase, 3)
	if err != nil {
		t.Fatal(err)
	}
	laterSched, _, _, err := buildTopVolumeSchedule(open(laterPath), floorToHour(decisions[0]), floorToHour(decisions[len(decisions)-1]), clockBase, 3)
	if err != nil {
		t.Fatal(err)
	}
	for _, epoch := range epochs {
		if epoch <= floorToHour(pivot) && !reflect.DeepEqual(baseSched[epoch], laterSched[epoch]) {
			t.Errorf("epoch %d admitted %v, then %v once later data changed", epoch, baseSched[epoch], laterSched[epoch])
		}
	}
}

// TestControlledClockDecisionIgnoresLaterRowPresence: whether rows exist
// after a decision is market data too. Two stores differ only in whether
// one selected item keeps trading after the pivot (neither has its row AT
// the pivot, so the difference is strictly later). The decisions through
// the pivot must be identical, and the silenced item's offer must simply go
// unfilled rather than be skipped.
//
// The pivot is the first decision. At a later one an item is eligible only
// once its last trade sold out, and that sale's last fill may be the very
// row at the pivot this test drops, so the drop would change whether the
// item was held there rather than anything after it.
func TestControlledClockDecisionIgnoresLaterRowPresence(t *testing.T) {
	sched := clockSchedule()
	decisions, _ := sched.Resolve()
	pivot := decisions[0]
	serveClockMapping(t)

	full := runClock(t, clockCfg(t, seedClockStore(t, nil), 1, 1), sched)
	silenced := int64(0)
	for _, d := range decisionsThrough(full, pivot) {
		if d.CycleTS == pivot {
			silenced = d.ItemID
			break
		}
	}
	if silenced == 0 {
		t.Fatal("the pivot decision selected nothing, so there is nothing to silence")
	}

	// The other items keep trading, so both stores still cover the cutoff.
	gapPath := seedClockStore(t, func(r *clockRow) bool {
		return r.itemID != silenced || r.ts != pivot
	})
	silentPath := seedClockStore(t, func(r *clockRow) bool {
		return r.itemID != silenced || r.ts < pivot
	})
	gap := runClock(t, clockCfg(t, gapPath, 1, 1), sched)
	silent := runClock(t, clockCfg(t, silentPath, 1, 1), sched)

	before := decisionsThrough(gap, pivot)
	selected := false
	for _, d := range before {
		selected = selected || (d.CycleTS == pivot && d.ItemID == silenced)
	}
	if !selected {
		t.Fatalf("item %d is not selected at the pivot even with later rows, so the fixture proves nothing: %+v", silenced, before)
	}
	if got := decisionsThrough(silent, pivot); !reflect.DeepEqual(got, before) {
		t.Errorf("rows vanishing after %d changed what earlier decisions selected:\nwith later rows    %+v\nwithout later rows %+v", pivot, before, got)
	}
	for _, l := range silent.Trace {
		if l.CycleTS == pivot && l.ItemID == silenced && l.Bought != 0 {
			t.Errorf("item %d bought %d units at %d with no market rows after it", l.ItemID, l.Bought, pivot)
		}
	}
}

// TestControlledClockResultIgnoresDataAfterCutoff: nothing after the cutoff
// -- rewritten prices, volumes, or an item that only appears there -- may
// change a single byte of the report.
func TestControlledClockResultIgnoresDataAfterCutoff(t *testing.T) {
	sched := clockSchedule()
	basePath := seedClockStore(t, nil)
	afterPath := seedClockStore(t, func(r *clockRow) bool {
		if r.ts > sched.CutoffTS {
			r.low, r.high, r.volume = r.low*3, r.low*3+700, 9000
		}
		return true
	})
	st, err := store.Open(afterPath)
	if err != nil {
		t.Fatal(err)
	}
	seedAdmissionRow(t, st, sched.CutoffTS+bucketSeconds5m, 4, 900, 100, 100_000)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	serveClockMapping(t)

	for _, w := range []struct{ h, s float64 }{{0.5, 0.5}, {3, 3}} {
		base := runClock(t, clockCfg(t, basePath, w.h, w.s), sched)
		after := runClock(t, clockCfg(t, afterPath, w.h, w.s), sched)
		baseJSON, _ := json.Marshal(base)
		afterJSON, _ := json.Marshal(after)
		if string(baseJSON) != string(afterJSON) {
			t.Errorf("H=%g S=%g: data after the cutoff changed the report:\nbase  %s\nafter %s", w.h, w.s, baseJSON, afterJSON)
		}
	}
}

// TestControlledClockRefusesUnmetEvidence: the data must cover the lookback
// before the first decision, any universe warm-up, and everything up to the
// cutoff. Each shortfall is its own refusal, and none of them is answered by
// moving a decision or the cutoff.
func TestControlledClockRefusesUnmetEvidence(t *testing.T) {
	path := seedClockStore(t, nil)
	serveClockMapping(t)
	lastTS := clockBase + (clockHours*12-1)*bucketSeconds5m

	cases := []struct {
		name     string
		universe UniverseMode
		sched    Schedule
		want     string
	}{
		{"before lookback", UniverseTopVolume,
			Schedule{Decisions: []int64{clockBase + 20*3600, clockBase + 30*3600}, CutoffTS: clockBase + 40*3600},
			"precedes the available lookback"},
		{"cutoff past data", UniverseTopVolume,
			Schedule{Decisions: []int64{clockBase + 30*3600}, CutoffTS: lastTS + 3600},
			"over-runs the collected data, which ends at"},
		{"admission warm-up", UniversePrefilter,
			Schedule{Decisions: []int64{clockBase + 30*3600}, CutoffTS: clockBase + 40*3600},
			"precedes the historical admission warm-up"},
	}
	seen := map[string]bool{}
	for _, c := range cases {
		sched := c.sched
		res, err := Run(context.Background(), clockCfg(t, path, 1, 1), Options{
			Source: SourceDB, Universe: c.universe, TopN: 3, RankByScore: true, Schedule: &sched,
		})
		if res != nil {
			t.Errorf("%s: a refused schedule must return no report, got %+v", c.name, res.Clock)
		}
		if _, ok := err.(*InsufficientDataError); !ok {
			t.Errorf("%s: want *InsufficientDataError, got %T: %v", c.name, err, err)
			continue
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %q does not explain %q", c.name, err, c.want)
		}
		if seen[err.Error()] {
			t.Errorf("%s: message %q is shared with another requirement", c.name, err)
		}
		seen[err.Error()] = true
	}
}

func TestRunRefusesScheduleWithLegacyBoundsOrAPISource(t *testing.T) {
	start := clockBase
	cases := []struct {
		name string
		opts Options
		want string
	}{
		{"api source", Options{Source: SourceAPI, TopN: 3, Schedule: clockSchedule()}, "requires source db"},
		{"start-ts", Options{Source: SourceDB, TopN: 3, Schedule: clockSchedule(), StartTS: &start}, "replaces the legacy grid"},
		{"end-ts", Options{Source: SourceDB, TopN: 3, Schedule: clockSchedule(), EndTS: &start}, "replaces the legacy grid"},
		{"last-decision-ts", Options{Source: SourceDB, TopN: 3, Schedule: clockSchedule(), LastDecisionTS: &start}, "replaces the legacy grid"},
		{"invalid shape", Options{Source: SourceDB, TopN: 3, Schedule: &Schedule{Decisions: []int64{2, 1}, CutoffTS: 5}}, "must be ascending"},
	}
	for _, c := range cases {
		_, err := Run(context.Background(), &config.Config{}, c.opts)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error = %v, want one naming %q", c.name, err, c.want)
		}
	}
}

// TestControlledClockSizesAgainstStillOpenBuys: a schedule that decides
// again while an earlier buy of the same item is still filling must count
// that buy's unfilled remainder against the rolling buy limit, not just its
// fills so far. Volume drops after the first decision, so its limit-bound
// order is still filling at the next ones; sizing those against fills alone
// would order the remainder a second time and over-run the limit.
func TestControlledClockSizesAgainstStillOpenBuys(t *testing.T) {
	const limit = 15
	first := clockBase + 26*3600
	path := seedClockStore(t, func(r *clockRow) bool {
		if r.itemID != 1 {
			return false
		}
		if r.ts > first {
			r.volume = 10
		}
		return true
	})
	serveClockMappingWithLimit(t, limit)
	sched := &Schedule{Every: &ScheduleEvery{StartTS: first, StepSeconds: 3600, Count: 6}, CutoffTS: clockBase + 40*3600}

	res := runClock(t, clockCfg(t, path, 3, 1), sched)

	if len(res.Trace) == 0 || res.Trace[0].CycleTS != first || res.Trace[0].Bought != limit {
		t.Fatalf("the first decision did not buy the whole limit of %d, so it was not limit-bound: %+v", limit, res.Trace)
	}
	if open := res.Trace[0].SellPlacedTS; open <= first+3600 {
		t.Fatalf("the first buy closed at %d, before the next decision at %d, so no decision overlaps it", open, first+3600)
	}
	window := int64(4 * 3600)
	decisions, _ := sched.Resolve()
	for _, d := range decisions {
		bought := 0
		for _, l := range res.Trace {
			if l.CycleTS > d-window && l.CycleTS <= d {
				bought += l.Bought
			}
		}
		if bought > limit {
			t.Errorf("decisions in the four hours ending %d bought %d units, over the limit of %d: %+v", d, bought, limit, res.Trace)
		}
	}
}
