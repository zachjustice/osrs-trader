package evaluate

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/store"
	"github.com/zachjustice/osrs-trader/internal/taxes"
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
			got := hourGate(c.Input.High, c.Input.Low, c.Input.Vol, cfg, c.Input.TaxRate)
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
				extras, ok := oneHourGate(int64(idF), oneHour, cfg, taxes.TaxRate)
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
				extras, ok := multiHourGate(rows, cfg, taxes.TaxRate)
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

// TestPrefilterMaxItemsTruncation asserts the STABLE truncation: 210 items
// tie on edge_flow, so a stable sort keeps exactly the first 200 in mapping
// order. Using sort.Slice (not SliceStable), or adding an item-ID
// tie-break, would keep a different 200 -- this test would flake across
// `go test -count=N` (sort.Slice) or silently change which 200 survive
// whenever mapping order isn't ID order (an ID tie-break) -- see
// Prefilter's doc comment.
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
}
