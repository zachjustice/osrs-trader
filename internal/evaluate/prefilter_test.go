package evaluate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
	"github.com/zachjustice/quality-flipping-algorithm/internal/taxes"
)

func parseItemID(t *testing.T, s string) int64 {
	t.Helper()
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		t.Fatalf("bad item id key %q: %v", s, err)
	}
	return id
}

// --- _hour_gate parity -------------------------------------------------

type hourGateFixtureCase struct {
	Name  string `json:"name"`
	Input struct {
		High         *float64 `json:"high"`
		Low          *float64 `json:"low"`
		Vol          float64  `json:"vol"`
		MinNetMargin float64  `json:"min_net_margin"`
		TaxRate      float64  `json:"tax_rate"`
	} `json:"input"`
	Output struct {
		Spread   float64 `json:"spread"`
		EdgeFlow float64 `json:"edge_flow"`
		Passes   bool    `json:"passes"`
	} `json:"output"`
}

func TestHourGateParity(t *testing.T) {
	var cases []hourGateFixtureCase
	loadFixture(t, "hour_gate.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}

	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			cfg := &config.Config{MinNetMargin: c.Input.MinNetMargin}
			got := hourGate(c.Input.High, c.Input.Low, c.Input.Vol, cfg.MinNetMargin, c.Input.TaxRate)
			if got.passes != c.Output.Passes {
				t.Errorf("passes: got %v want %v", got.passes, c.Output.Passes)
			}
			assertAlmostEqual(t, "spread", got.spread, c.Output.Spread, epsArith)
			assertAlmostEqual(t, "edgeFlow", got.edgeFlow, c.Output.EdgeFlow, epsArith)
		})
	}
}

// OneHourSnapshotFixture mirrors the raw /1h endpoint shape the fixture
// embeds (avgHighPrice/avgLowPrice/highPriceVolume/lowPriceVolume),
// distinct from OneHourSnapshot's Go field names.
type OneHourSnapshotFixture struct {
	AvgHighPrice    *float64 `json:"avgHighPrice"`
	AvgLowPrice     *float64 `json:"avgLowPrice"`
	HighPriceVolume *float64 `json:"highPriceVolume"`
	LowPriceVolume  *float64 `json:"lowPriceVolume"`
}

func (f OneHourSnapshotFixture) toSnapshot() OneHourSnapshot {
	s := OneHourSnapshot{AvgHighPrice: f.AvgHighPrice, AvgLowPrice: f.AvgLowPrice}
	if f.HighPriceVolume != nil {
		s.HighPriceVolume = *f.HighPriceVolume
	}
	if f.LowPriceVolume != nil {
		s.LowPriceVolume = *f.LowPriceVolume
	}
	return s
}

// --- _one_hour_gate / _multi_hour_gate: which gate runs, and its result ---

type gateExtrasFixture struct {
	Spread1h      float64 `json:"spread_1h"`
	Vol1h         float64 `json:"vol_1h"`
	EdgeFlow      float64 `json:"edge_flow"`
	PrefilterPath string  `json:"prefilter_path"`
}

type gateSelectionFixtureCase struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Input struct {
		Item    map[string]any                    `json:"item"`
		OneHour map[string]OneHourSnapshotFixture `json:"one_hour"`
		Rows    [][3]*float64                     `json:"rows"`
	} `json:"input"`
	Output *gateExtrasFixture `json:"output"`
}

func assertGateResult(t *testing.T, ok bool, extras prefilterExtras, want *gateExtrasFixture) {
	t.Helper()
	if want == nil {
		if ok {
			t.Errorf("expected gate to reject, got extras %+v", extras)
		}
		return
	}
	if !ok {
		t.Fatalf("expected gate to pass with %+v, got reject", *want)
	}
	assertAlmostEqual(t, "spread1h", extras.spread1h, want.Spread1h, epsArith)
	assertAlmostEqual(t, "vol1h", extras.vol1h, want.Vol1h, epsArith)
	assertAlmostEqual(t, "edgeFlow", extras.edgeFlow, want.EdgeFlow, epsArith)
	if extras.prefilterPath != want.PrefilterPath {
		t.Errorf("prefilterPath: got %q want %q", extras.prefilterPath, want.PrefilterPath)
	}
}

func TestGateSelectionParity(t *testing.T) {
	var cases []gateSelectionFixtureCase
	loadFixture(t, "gate_selection.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	cfg := &config.Config{MinNetMargin: 0.01}

	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			switch c.Kind {
			case "one_hour":
				oneHour := make(map[int64]OneHourSnapshot, len(c.Input.OneHour))
				for k, v := range c.Input.OneHour {
					oneHour[parseItemID(t, k)] = v.toSnapshot()
				}
				idF, ok := c.Input.Item["id"].(float64)
				if !ok {
					t.Fatalf("item.id missing/not numeric: %v", c.Input.Item)
				}
				extras, ok := oneHourGate(int64(idF), oneHour, cfg.MinNetMargin, taxes.TaxRate)
				assertGateResult(t, ok, extras, c.Output)
			case "multi_hour":
				rows := make([]store.HourlyMetric, len(c.Input.Rows))
				for i, r := range c.Input.Rows {
					// multiHourGate reads AskQ/BidQ, not AskVWAP/BidVWAP;
					// the fixture's [high, low, vol] triples feed straight
					// into hourGate's high/low regardless of which
					// HourlyMetric field they arrive in, so the same
					// values populate both here.
					rows[i] = store.HourlyMetric{
						AskVWAP: r[0], BidVWAP: r[1],
						AskQ: r[0], BidQ: r[1],
						Volume: int64(*r[2]),
					}
				}
				extras, ok := multiHourGate(rows, cfg.MinNetMargin, taxes.TaxRate)
				assertGateResult(t, ok, extras, c.Output)
			default:
				t.Fatalf("unknown kind %q", c.Kind)
			}
		})
	}
}

// --- Prefilter end to end: real snapshot, blacklist/members/limit rules,
// and the multi-vs-1h gate selection rule. The MaxPrefilterItems stable-sort
// truncation tie has its own test (TestPrefilterMaxItemsTruncation) because
// its fixture's "output" field is a bare []int64, not []object.
// -------------------------------------------------------------------------

type mappingItemFixture struct {
	ID      int64    `json:"id"`
	Name    string   `json:"name"`
	Limit   *float64 `json:"limit"`
	Members bool     `json:"members"`
}

func (f mappingItemFixture) toMappingItem() MappingItem {
	m := MappingItem{ID: f.ID, Name: f.Name, Members: f.Members}
	if f.Limit != nil {
		l := int64(*f.Limit)
		m.Limit = &l
	}
	return m
}

type prefilterOutRow struct {
	ID            int64  `json:"id"`
	Limit         *int64 `json:"limit"`
	PrefilterPath string `json:"prefilter_path"`
	// EdgeFlow is recorded only on some rows; absent means unchecked.
	EdgeFlow *float64 `json:"edge_flow"`
}

type prefilterFullFixtureCase struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Input struct {
		Mapping      []mappingItemFixture              `json:"mapping"`
		OneHour      map[string]OneHourSnapshotFixture `json:"one_hour"`
		BlacklistIDs []int64                           `json:"blacklist_ids"`
		Members      *bool                             `json:"members"`
		HistoryHours *int                              `json:"history_hours"`
		Now          float64                           `json:"now"`
	} `json:"input"`
	// Output is decoded per case: every case except
	// max_prefilter_items_stable_truncation_tie uses []prefilterOutRow; that
	// one case dumps a bare []int64 instead (see TestPrefilterMaxItemsTruncation).
	Output json.RawMessage `json:"output"`
}

// fakeStore implements MarketStore by returning a fixed rows-per-item map,
// for the multi-hour-gate-selection cases which don't need a real SQLite
// store.
type fakeStore struct {
	hourly map[int64][]store.HourlyMetric
}

func (f fakeStore) HourlyMetrics(startTS, endTS int64, itemIDs []int64, bidQ float64) (map[int64][]store.HourlyMetric, error) {
	return f.hourly, nil
}

type recordingStore struct {
	hourly             map[int64][]store.HourlyMetric
	startTS, endTS     int64
	itemIDs            []int64
	bidQ               float64
	hourlyMetricsCalls int
}

func (s *recordingStore) HourlyMetrics(startTS, endTS int64, itemIDs []int64, bidQ float64) (map[int64][]store.HourlyMetric, error) {
	s.startTS = startTS
	s.endTS = endTS
	s.itemIDs = itemIDs
	s.bidQ = bidQ
	s.hourlyMetricsCalls++
	return s.hourly, nil
}

func TestPrefilterWrapperMatchesPreparedMetricsCore(t *testing.T) {
	high, low := 200.0, 100.0
	limit := int64(1000)
	mapping := []MappingItem{
		{ID: 30, Name: "multi", Limit: &limit},
		{ID: 20, Name: "fallback", Limit: &limit},
		{ID: 10, Name: "absent", Limit: &limit},
	}
	oneHour := map[int64]OneHourSnapshot{
		20: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 500, LowPriceVolume: 500},
	}
	rows := make([]store.HourlyMetric, PrefilterMinHistoryHours)
	for i := range rows {
		rows[i] = store.HourlyMetric{AskQ: &high, BidQ: &low, Volume: 1000}
	}
	hourly := map[int64][]store.HourlyMetric{30: rows}
	cfg := &config.Config{MinNetMargin: 0.01, Members: true}
	now := float64(2_000_000_000)
	recorder := &recordingStore{hourly: hourly}

	wrapped, err := Prefilter(mapping, oneHour, cfg, recorder, now)
	if err != nil {
		t.Fatalf("Prefilter: %v", err)
	}
	prepared, audits := PrefilterFromMetrics(mapping, oneHour, cfg, hourly, nil)
	if !reflect.DeepEqual(wrapped, prepared) {
		t.Fatalf("wrapper/core mismatch:\nwrapper=%+v\ncore=%+v", wrapped, prepared)
	}
	if audits != nil {
		t.Fatalf("nil audit request allocated rows: %+v", audits)
	}
	if recorder.hourlyMetricsCalls != 1 {
		t.Fatalf("HourlyMetrics calls: got %d want 1", recorder.hourlyMetricsCalls)
	}
	wantStart := int64(now) - int64(PrefilterWindowHours*3600)
	if recorder.startTS != wantStart || recorder.endTS != int64(now) || recorder.itemIDs != nil || recorder.bidQ != PrefilterBidQuantile {
		t.Errorf("HourlyMetrics args: got start=%d end=%d ids=%v q=%v; want start=%d end=%d ids=nil q=%v",
			recorder.startTS, recorder.endTS, recorder.itemIDs, recorder.bidQ,
			wantStart, int64(now), PrefilterBidQuantile)
	}
}

func TestPrefilterFromMetricsAudit(t *testing.T) {
	high, low := 200.0, 100.0
	limit, zero := int64(1000), int64(0)
	mapping := []MappingItem{
		{ID: 1, Name: "blacklist", Limit: &limit},
		{ID: 2, Name: "zero limit", Limit: &zero},
		{ID: 3, Name: "members", Limit: &limit, Members: true},
		{ID: 4, Name: "fallback pass", Limit: nil},
		{ID: 5, Name: "fallback absent", Limit: &limit},
		{ID: 6, Name: "multi pass", Limit: &limit},
		{ID: 7, Name: "not audited", Limit: &limit},
	}
	oneHour := map[int64]OneHourSnapshot{
		1: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 500, LowPriceVolume: 500},
		2: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 500, LowPriceVolume: 500},
		3: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 500, LowPriceVolume: 500},
		4: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 500, LowPriceVolume: 500},
	}
	passRows := make([]store.HourlyMetric, PrefilterMinHistoryHours)
	for i := range passRows {
		passRows[i] = store.HourlyMetric{AskQ: &high, BidQ: &low, Volume: 2000}
	}
	hourly := map[int64][]store.HourlyMetric{
		1: passRows[:3],
		4: passRows[:5],
		6: passRows,
	}
	cfg := &config.Config{MinNetMargin: 0.01, BlacklistIDs: []int64{1}, Members: false}
	auditIDs := map[int64]struct{}{1: {}, 2: {}, 3: {}, 4: {}, 5: {}, 6: {}, 999: {}}

	out, audits := PrefilterFromMetrics(mapping, oneHour, cfg, hourly, auditIDs)
	if got, want := idsOf(out), []int64{6, 4}; !reflect.DeepEqual(got, want) {
		t.Fatalf("output ids: got %v want %v", got, want)
	}
	if len(audits) != 6 {
		t.Fatalf("audit rows: got %d want 6: %+v", len(audits), audits)
	}
	byID := make(map[int64]PrefilterAudit, len(audits))
	for _, a := range audits {
		byID[a.ItemID] = a
	}
	if _, exists := byID[7]; exists {
		t.Fatal("created an audit row for an unrequested item")
	}
	if _, exists := byID[999]; exists {
		t.Fatal("created an audit row for an ID absent from mapping")
	}
	for id, wantReason := range map[int64]string{1: "blacklist", 2: "limit", 3: "members"} {
		a := byID[id]
		if a.StructuralReason != wantReason || a.PrefilterPath != "1h" || a.PassingHours != 1 || a.Denominator != 1 || a.EdgeFlow == 0 || a.PreMaxRank != 0 || a.MaxAdmitted {
			t.Errorf("structural audit %d: got %+v want reason=%q with gate evidence but no rank/admission", id, a, wantReason)
		}
	}
	if a := byID[1]; a.HistoryHours != 3 {
		t.Errorf("blacklisted item history hours: got %d want 3", a.HistoryHours)
	}
	if a := byID[4]; a.HistoryHours != 5 || a.PrefilterPath != "1h" || a.PassingHours != 1 || a.Denominator != 1 || a.PreMaxRank != 2 || !a.MaxAdmitted || a.EdgeFlow == 0 {
		t.Errorf("fallback pass audit: got %+v", a)
	}
	if a := byID[5]; a.HistoryHours != 0 || a.PrefilterPath != "1h" || a.PassingHours != 0 || a.Denominator != 0 || a.PreMaxRank != 0 || a.MaxAdmitted {
		t.Errorf("missing fallback audit: got %+v", a)
	}
	if a := byID[6]; a.HistoryHours != PrefilterMinHistoryHours || a.PrefilterPath != "multi" || a.PassingHours != PrefilterMinHistoryHours || a.Denominator != PrefilterMinHistoryHours || a.PreMaxRank != 1 || !a.MaxAdmitted || a.EdgeFlow == 0 {
		t.Errorf("multi pass audit: got %+v", a)
	}
}

func TestAdmissionChecksMatchPrefilterVerdictAndReason(t *testing.T) {
	passHigh, marginHigh, low := 200.0, 120.0, 100.0
	limit, zero := int64(1000), int64(0)
	mapping := []MappingItem{
		{ID: 1, Limit: &limit}, // blacklist
		{ID: 2, Limit: &zero},  // fixed limit
		{ID: 3, Limit: &limit, Members: true},
		{ID: 4, Limit: &limit}, // margin
		{ID: 5, Limit: &limit}, // admitted
	}
	oneHour := make(map[int64]OneHourSnapshot)
	for _, item := range mapping {
		high := &passHigh
		if item.ID == 4 {
			high = &marginHigh
		}
		oneHour[item.ID] = OneHourSnapshot{AvgHighPrice: high, AvgLowPrice: &low, HighPriceVolume: 5000, LowPriceVolume: 5000}
	}
	cfg := &config.Config{BlacklistIDs: []int64{1}, Members: false, MinNetMargin: 0.2}
	requested := map[int64]struct{}{1: {}, 2: {}, 3: {}, 4: {}, 5: {}}
	admitted, audits := PrefilterFromMetrics(mapping, oneHour, cfg, nil, requested)
	if got, want := idsOf(admitted), []int64{5}; !reflect.DeepEqual(got, want) {
		t.Fatalf("admitted ids: got %v want %v", got, want)
	}
	profile := ConfigProfile(cfg)
	if got, want := idsOf(AdmitPrefilter(MeasurePrefilter(mapping, oneHour, nil), profile)), idsOf(admitted); !reflect.DeepEqual(got, want) {
		t.Fatalf("AdmitPrefilter ids: got %v want %v", got, want)
	}
	for i, item := range mapping {
		m, limitOK := measureItem(item, nil, oneHour, taxes.TaxRate)
		checks := AdmissionChecks(m, profile)
		if got, want := []string{checks[0].Name, checks[1].Name, checks[2].Name}, []string{CheckBlacklist, CheckMembers, CheckMinNetMargin}; !reflect.DeepEqual(got, want) {
			t.Fatalf("item %d check names: got %v want %v", item.ID, got, want)
		}
		structural := structuralReason(checks[0], checks[1], limitOK)
		if got := audits[i].StructuralReason; got != structural {
			t.Errorf("item %d structural reason: got %q want %q", item.ID, got, structural)
		}
		wantAdmitted := checks[0].Passed && limitOK && checks[1].Passed && checks[2].Passed
		if got := audits[i].MaxAdmitted; got != wantAdmitted {
			t.Errorf("item %d admission: got %v want %v; checks=%+v", item.ID, got, wantAdmitted, checks)
		}
		if structural == "" && !checks[2].Passed && audits[i].PreMaxRank != 0 {
			t.Errorf("item %d margin rejection acquired rank %d", item.ID, audits[i].PreMaxRank)
		}
	}
}

func TestPrefilterFullParity(t *testing.T) {
	var cases []prefilterFullFixtureCase
	loadFixture(t, "prefilter_full.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}

	for _, c := range cases {
		if c.Name == "max_prefilter_items_stable_truncation_tie" {
			continue // its own test below (bare []int64 output shape)
		}
		t.Run(c.Name, func(t *testing.T) {
			mapping := make([]MappingItem, len(c.Input.Mapping))
			for i, m := range c.Input.Mapping {
				mapping[i] = m.toMappingItem()
			}
			oneHour := make(map[int64]OneHourSnapshot, len(c.Input.OneHour))
			for k, v := range c.Input.OneHour {
				oneHour[parseItemID(t, k)] = v.toSnapshot()
			}
			cfg := &config.Config{MinNetMargin: 0.01, BlacklistIDs: c.Input.BlacklistIDs, Members: true}
			if c.Input.Members != nil {
				cfg.Members = *c.Input.Members
			}

			var hstore MarketStore
			if c.Input.HistoryHours != nil {
				hourly := make(map[int64][]store.HourlyMetric)
				for _, m := range mapping {
					rows := make([]store.HourlyMetric, *c.Input.HistoryHours)
					for i := range rows {
						high, low := 200.0, 100.0
						// multiHourGate reads AskQ/BidQ; set them alongside
						// AskVWAP/BidVWAP so this synthetic history clears
						// the gate the same way real quantile-priced rows
						// would.
						rows[i] = store.HourlyMetric{AskVWAP: &high, BidVWAP: &low, AskQ: &high, BidQ: &low, Volume: 1000}
					}
					hourly[m.ID] = rows
				}
				hstore = fakeStore{hourly: hourly}
			}

			var wantRows []prefilterOutRow
			if err := json.Unmarshal(c.Output, &wantRows); err != nil {
				t.Fatalf("unmarshal output: %v", err)
			}

			out, err := Prefilter(mapping, oneHour, cfg, hstore, c.Input.Now)
			if err != nil {
				t.Fatalf("Prefilter: %v", err)
			}
			if len(out) != len(wantRows) {
				t.Fatalf("length: got %d want %d, got ids=%v", len(out), len(wantRows), idsOf(out))
			}
			for i, o := range out {
				want := wantRows[i]
				if o.ID != want.ID {
					t.Errorf("[%d] id: got %d want %d", i, o.ID, want.ID)
				}
				if want.PrefilterPath != "" && o.PrefilterPath != want.PrefilterPath {
					t.Errorf("[%d] prefilter_path: got %q want %q", i, o.PrefilterPath, want.PrefilterPath)
				}
				if want.Limit != nil && o.Limit != *want.Limit {
					t.Errorf("[%d] limit: got %d want %d", i, o.Limit, *want.Limit)
				}
				if want.EdgeFlow != nil {
					assertAlmostEqual(t, fmt.Sprintf("[%d] edge_flow", i), o.EdgeFlow, *want.EdgeFlow, epsArith)
				}
			}
		})
	}
}

func idsOf(out []PrefilterItem) []int64 {
	ids := make([]int64, len(out))
	for i, o := range out {
		ids[i] = o.ID
	}
	return ids
}

// TestPrefilterRejectsUnstableSort statically guards the sort operation itself.
// The all-equal data fixture below protects survivor order and truncation, but
// Go's unstable sorter may leave an all-equal input untouched.
func TestPrefilterRejectsUnstableSort(t *testing.T) {
	source, err := os.ReadFile("prefilter.go")
	if err != nil {
		t.Fatalf("read prefilter.go: %v", err)
	}
	if bytes.Contains(source, []byte("sort.Slice(")) {
		t.Fatal("prefilter.go must use sort.SliceStable; sort.Slice does not preserve mapping order for edge-flow ties")
	}
}

// TestPrefilterMaxItemsTruncation asserts the STABLE truncation: 210 items
// tie on edge_flow, so a stable sort keeps exactly the first 200 in mapping
// order. This data test protects expected survivor order and the
// MaxPrefilterItems boundary; TestPrefilterRejectsUnstableSort separately
// protects the required stable-sort operation. See Prefilter's doc comment.
func TestPrefilterMaxItemsTruncation(t *testing.T) {
	var cases []prefilterFullFixtureCase
	loadFixture(t, "prefilter_full.json", &cases)

	idx := -1
	for i, c := range cases {
		if c.Name == "max_prefilter_items_stable_truncation_tie" {
			idx = i
			break
		}
	}
	if idx < 0 {
		t.Fatal("fixture case max_prefilter_items_stable_truncation_tie not found")
	}
	c := cases[idx]
	var wantIDs []int64
	if err := json.Unmarshal(c.Output, &wantIDs); err != nil {
		t.Fatalf("unmarshal output: %v", err)
	}

	mapping := make([]MappingItem, len(c.Input.Mapping))
	for i, m := range c.Input.Mapping {
		mapping[i] = m.toMappingItem()
	}
	oneHour := make(map[int64]OneHourSnapshot, len(c.Input.OneHour))
	for k, v := range c.Input.OneHour {
		oneHour[parseItemID(t, k)] = v.toSnapshot()
	}
	cfg := &config.Config{MinNetMargin: 0.01, Members: true}

	out, err := Prefilter(mapping, oneHour, cfg, nil, c.Input.Now)
	if err != nil {
		t.Fatalf("Prefilter: %v", err)
	}
	if len(out) != MaxPrefilterItems {
		t.Fatalf("truncated length: got %d want %d", len(out), MaxPrefilterItems)
	}
	if len(out) != len(wantIDs) {
		t.Fatalf("length mismatch vs fixture: got %d want %d", len(out), len(wantIDs))
	}
	for i, o := range out {
		if o.ID != wantIDs[i] {
			t.Errorf("[%d] id: got %d want %d (survivor order must match the stable sort's expected output)", i, o.ID, wantIDs[i])
		}
	}

	requested := map[int64]struct{}{
		mapping[0].ID:                   {},
		mapping[MaxPrefilterItems-1].ID: {},
		mapping[MaxPrefilterItems].ID:   {},
	}
	coreOut, audits := PrefilterFromMetrics(mapping, oneHour, cfg, nil, requested)
	if !reflect.DeepEqual(coreOut, out) {
		t.Fatalf("prepared core changed stable truncation: got ids=%v want ids=%v", idsOf(coreOut), idsOf(out))
	}
	byID := make(map[int64]PrefilterAudit, len(audits))
	for _, a := range audits {
		byID[a.ItemID] = a
	}
	for _, tc := range []struct {
		id       int64
		rank     int
		admitted bool
	}{
		{mapping[0].ID, 1, true},
		{mapping[MaxPrefilterItems-1].ID, MaxPrefilterItems, true},
		{mapping[MaxPrefilterItems].ID, MaxPrefilterItems + 1, false},
	} {
		a := byID[tc.id]
		if a.PreMaxRank != tc.rank || a.MaxAdmitted != tc.admitted {
			t.Errorf("audit item %d: got rank=%d admitted=%v want rank=%d admitted=%v", tc.id, a.PreMaxRank, a.MaxAdmitted, tc.rank, tc.admitted)
		}
	}
}
