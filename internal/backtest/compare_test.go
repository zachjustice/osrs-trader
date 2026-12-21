package backtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
)

// The comparison fixture: compareHours of the clock fixture's three items,
// enough for the Prefilter's 168-hour admission window ahead of three
// hourly decisions and a cutoff 90 minutes after the last.
const compareHours = 172

var compareDecisions = []int64{clockBase + 168*3600, clockBase + 169*3600, clockBase + 170*3600}

const compareCutoff = clockBase + 171*3600 + 1800

func compareFixture(t *testing.T) *config.Config {
	t.Helper()
	path := seedClockStoreHours(t, compareHours, nil)
	serveClockMapping(t)
	cfg := testCfg(t, path)
	cfg.MinProfitPerSlot = 100
	cfg.MinNetMargin = 0
	return cfg
}

// compareManifest pairs the control with relative-touch on both DB
// replays, under manual revisits, from 8.5M gold and eight Slots.
func compareManifest(t *testing.T) Manifest {
	t.Helper()
	raw := `{
		"manifest_version": 1, "seed": 545, "treatment": "experiment",
		"replays": ["db-prefilter", "db-top-volume"], "top_n": 3,
		"clock": {"decisions": [6724800, 6728400, 6732000], "cutoff_ts": 6737400},
		"execution": {"revisit": {"policy": "manual", "every_seconds": 1800}, "holding_mark": "bid", "replay_fill_rate": 0.1},
		"personal_context": {"gold": 8500000, "slots": 8},
		"control": {"name": "control", "horizon_minutes": 60},
		"variant": {"name": "relative-touch", "horizon_minutes": 60, "experiment": "relative-touch"}
	}`
	m, err := ParseManifest([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m.Clock.Decisions, compareDecisions) || m.Clock.CutoffTS != compareCutoff {
		t.Fatalf("the literal clock %v..%d is not the fixture's", m.Clock.Decisions, m.Clock.CutoffTS)
	}
	return *m
}

func mustCompare(t *testing.T, cfg *config.Config, m Manifest) (*Comparison, []byte) {
	t.Helper()
	c, err := Compare(context.Background(), cfg, m)
	if err != nil {
		t.Fatalf("Compare: %v", err)
	}
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return c, raw
}

func f64(v float64) *float64 { return &v }

type checkpointProgressFunc func([]byte) (int, error)

func (f checkpointProgressFunc) Write(p []byte) (int, error) { return f(p) }

func TestCompareCheckpointingUsesPinnedMapping(t *testing.T) {
	cfg := compareFixture(t)
	m := compareManifest(t)
	_, want := mustCompare(t, cfg, m)

	// A cache refresh can change /mapping while a long comparison is
	// running. Alter the cached mapping when the first replay is saved,
	// before the variant or second replay reads it.
	files, err := filepath.Glob(filepath.Join(cfg.CacheDir, "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("mapping cache files = %v, %v", files, err)
	}
	changed := false
	progress := checkpointProgressFunc(func(p []byte) (int, error) {
		if !changed && bytes.HasPrefix(p, []byte("checkpoint: saved ")) {
			changed = true
			if err := os.WriteFile(files[0], []byte(`[{"id":1,"name":"changed","limit":1,"members":false}]`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return len(p), nil
	})
	dir := t.TempDir()
	c, _, err := CompareCheckpointing(context.Background(), cfg, m, false, dir, progress)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if !changed || !bytes.Equal(got, want) {
		t.Fatalf("checkpointed comparison changed after mapping refresh:\n%s\nwant %s", got, want)
	}

	// A fresh comparison must still check the current input pins.
	var resumed bytes.Buffer
	if _, _, err := CompareCheckpointing(context.Background(), cfg, m, false, dir, &resumed); err == nil ||
		!strings.Contains(err.Error(), "input pins mismatch") || strings.Contains(resumed.String(), "checkpoint: reused") {
		t.Fatalf("changed mapping accepted on resume: %v, %s", err, &resumed)
	}
}

func TestCompareCheckpointingRejectsReorderedMapping(t *testing.T) {
	cfg := compareFixture(t)
	m := compareManifest(t)
	dir := t.TempDir()
	first, _, err := CompareCheckpointing(context.Background(), cfg, m, false, dir, nil)
	if err != nil {
		t.Fatal(err)
	}

	files, err := filepath.Glob(filepath.Join(cfg.CacheDir, "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("mapping cache files = %v, %v", files, err)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	slices.Reverse(rows)
	raw, err = json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files[0], raw, 0o600); err != nil {
		t.Fatal(err)
	}

	// The established report pin is order-independent. Checkpoint reuse
	// must additionally preserve order, because admission ties depend on it.
	ordinary, _ := mustCompare(t, cfg, m)
	if *ordinary.Manifest.Pins.Mapping != *first.Manifest.Pins.Mapping {
		t.Fatalf("ordinary mapping identity changed on reordering: %+v vs %+v", ordinary.Manifest.Pins.Mapping, first.Manifest.Pins.Mapping)
	}
	var progress bytes.Buffer
	if _, _, err := CompareCheckpointing(context.Background(), cfg, m, false, dir, &progress); err == nil ||
		!strings.Contains(err.Error(), "ordered mapping") || strings.Contains(progress.String(), "checkpoint: reused") {
		t.Fatalf("reordered mapping accepted on resume: %v, %s", err, &progress)
	}
}

// TestPairedDifferenceMatchesHandComputation: every difference is variant
// minus control of an aggregate total, and the rate difference is between
// the arms' total sold profit over total occupied Slot-hours -- not the
// mean of anything per trade, and not whatever rate a report carried.
func TestPairedDifferenceMatchesHandComputation(t *testing.T) {
	control := Economics{
		SoldProfitGP: 12_000, ValuationInclusiveProfitGP: f64(11_500),
		OccupiedSlotHours: 8, IdleSlotHours: 16, CapitalGPHours: 400_000,
		RealizedGPPerSlotHour: f64(999_999), // stale: the difference recomputes it
		Terminal:              TerminalInventory{CostGP: 5_000},
		Losses:                LossTail{LossGP: -1_000, MaxDrawdownGP: 1_500},
	}
	variant := Economics{
		SoldProfitGP: 30_000, ValuationInclusiveProfitGP: f64(27_000),
		OccupiedSlotHours: 12, IdleSlotHours: 12, CapitalGPHours: 650_000,
		Terminal: TerminalInventory{CostGP: 9_000},
		Losses:   LossTail{LossGP: -4_000, MaxDrawdownGP: 3_000},
	}
	// By hand: 30,000/12 - 12,000/8 = 2,500 - 1,500 = 1,000 gp/slot-hr.
	// A mean of two trades' ratios (say 20,000/2 and 10,000/10 in the
	// variant) would give 5,500 instead.
	want := PairedDifference{
		SoldProfitGP: 18_000, ValuationInclusiveProfitGP: f64(15_500),
		OccupiedSlotHours: 4, IdleSlotHours: -4, RealizedGPPerSlotHour: f64(1_000),
		CapitalGPHours: 250_000, OutstandingCostGP: 4_000, LossGP: -3_000, MaxDrawdownGP: 1_500,
	}
	if got := pairedDifference(control, variant); !reflect.DeepEqual(got, want) {
		t.Errorf("difference = %+v\nwant         %+v", got, want)
	}

	idle := control
	idle.SoldProfitGP, idle.OccupiedSlotHours, idle.ValuationInclusiveProfitGP = 0, 0, nil
	got := pairedDifference(idle, variant)
	if got.RealizedGPPerSlotHour != nil || got.ValuationInclusiveProfitGP != nil {
		t.Errorf("an arm with no occupied Slot-hours and an unknown valuation gave rate %v and valuation %v, want both unavailable",
			got.RealizedGPPerSlotHour, got.ValuationInclusiveProfitGP)
	}
	if got.SoldProfitGP != 30_000 {
		t.Errorf("sold profit difference = %v, want 30,000", got.SoldProfitGP)
	}
}

// TestCompareReproducesByteIdenticalResults: one manifest and seed give
// byte-identical results, the pinned manifest the comparison returns gives
// them again, and each arm's figures are the canonical replay's own.
func TestCompareReproducesByteIdenticalResults(t *testing.T) {
	cfg := compareFixture(t)
	m := compareManifest(t)
	first, raw := mustCompare(t, cfg, m)
	_, again := mustCompare(t, cfg, m)
	if !bytes.Equal(raw, again) {
		t.Fatalf("the same manifest gave different results:\n%s\n%s", raw, again)
	}
	pinnedRaw, err := json.Marshal(first.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := ParseManifest(pinnedRaw)
	if err != nil {
		t.Fatalf("the pinned manifest does not parse: %v\n%s", err, pinnedRaw)
	}
	if _, fromPinned := mustCompare(t, cfg, *pinned); !bytes.Equal(raw, fromPinned) {
		t.Errorf("the pinned manifest gave different results:\n%s\n%s", raw, fromPinned)
	}

	p := first.Manifest.Pins
	if p == nil || p.Input == nil || p.Input.Rows == 0 || *p.Input.LastTS > compareCutoff || p.Mapping == nil ||
		p.Mapping.Items != 4 || p.TaxRules == nil || p.Prediction == nil || p.SchemaSHA256 == "" || p.CodeVersion == "" ||
		*p.Contracts != (Contracts{Manifest: ManifestVersion, Comparison: ComparisonVersion, Economics: EconomicsVersion}) {
		t.Errorf("pins = %+v, want every input identity", p)
	}
	if len(p.Admission) != 4 {
		t.Errorf("admission pins = %+v, want each arm on each replay", p.Admission)
	}
	if c := first.Manifest.Clock; !reflect.DeepEqual(c.Decisions, compareDecisions) || c.SHA256 != clockSHA256(compareDecisions, compareCutoff) {
		t.Errorf("pinned clock = %+v", c)
	}
	if pr := first.Manifest.Variant.Profile; pr == nil || pr.Experiment == nil || pr.Experiment.Name != "relative-touch" || pr.BuyWindowHours != 0.5 {
		t.Errorf("variant profile = %+v", pr)
	}

	if len(first.Replays) != 2 || first.Replays[0].Role != RolePrimary || first.Replays[1].Role != RoleSensitivityControl {
		t.Fatalf("replays = %+v, want the primary prefilter then the top-volume sensitivity control", first.Replays)
	}
	traded := false
	for _, rc := range first.Replays {
		universe := UniversePrefilter
		if rc.Replay == ReplayDBTopVolume {
			universe = UniverseTopVolume
		}
		sc := rc.Scenarios[0]
		for _, arm := range []struct {
			out ArmOutcome
			exp string
		}{{sc.Control, ""}, {sc.Variant, "relative-touch"}} {
			direct := directReplay(t, cfg, universe, arm.exp, &m.Personal)
			if !reflect.DeepEqual(arm.out.Economics, direct.Economics) || arm.out.AdmissionSHA256 != *direct.UniverseSHA256 {
				t.Errorf("%s arm %s differs from a direct replay:\n%+v\n%+v", rc.Replay, arm.out.Name, arm.out.Economics, direct.Economics)
			}
			traded = traded || arm.out.Economics.OccupiedSlotHours > 0
		}
		if want := pairedDifference(sc.Control.Economics, sc.Variant.Economics); !reflect.DeepEqual(sc.Difference, want) {
			t.Errorf("%s difference = %+v, want %+v", rc.Replay, sc.Difference, want)
		}
	}
	if !traded {
		t.Fatal("no arm occupied a Slot, so the fixture compares nothing")
	}
}

func directReplay(t *testing.T, cfg *config.Config, universe UniverseMode, exp string, personal *PersonalContext) *Result {
	t.Helper()
	tier, err := cfg.TierConfig(60)
	if err != nil {
		t.Fatal(err)
	}
	m := compareManifest(t)
	m.Control.Experiment = exp
	terms, err := m.terms(m.Control)
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{Source: SourceDB, Universe: universe, TopN: 3, Schedule: terms.schedule(),
		HoldingMark: MarkBid, ReplayFillRate: 0.1, Personal: personal, RankByScore: true}
	opts.Experiment, _ = evaluate.ParseExperiment(exp)
	res, err := Run(context.Background(), tier, opts)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// TestCompareRejectsEachIncompatiblePairing: an arm that states its own
// clock, cutoff, resources or execution assumption differently from the
// other is refused before anything runs, with the mismatch named; so is an
// arm differing in something other than the declared treatment.
func TestCompareRejectsEachIncompatiblePairing(t *testing.T) {
	cfg := testCfg(t, t.TempDir()+"/absent.db")
	cases := []struct {
		name  string
		edit  func(*Manifest)
		kind  string
		names string
	}{
		{"decision clock", func(m *Manifest) {
			c := m.Clock
			c.Decisions = []int64{compareDecisions[0], compareDecisions[1], compareDecisions[2] + 1800}
			m.Variant.Clock = &c
		}, MismatchClock, "first differing at decision 3 (6732000 vs 6733800)"},
		{"boundary", func(m *Manifest) {
			c := m.Clock
			c.CutoffTS += 3600
			m.Variant.Clock = &c
		}, MismatchBoundary, "accounting cutoff is 6737400 and relative-touch's is 6741000"},
		{"resources", func(m *Manifest) {
			m.Variant.Personal = &PersonalContext{Gold: 2_000_000, Slots: 8}
		}, MismatchResources, "gold (8500000 vs 2000000)"},
		{"replay fill rate", func(m *Manifest) {
			e := m.Execution
			e.ReplayFillRate = 0.2
			m.Variant.Execution = &e
		}, MismatchExecution, "replay_fill_rate (0.1 vs 0.2)"},
		{"revisit policy", func(m *Manifest) {
			e := m.Execution
			e.Revisit = ManifestRevisit{Policy: RevisitZeroDelay}
			m.Variant.Execution = &e
		}, MismatchExecution, "revisit policy (manual every 1800s offset 0s vs zero-delay)"},
		{"holding mark", func(m *Manifest) {
			e := m.Execution
			e.HoldingMark = MarkAsk
			m.Variant.Execution = &e
		}, MismatchExecution, "holding_mark (bid vs ask)"},
		{"horizon under an experiment treatment", func(m *Manifest) {
			m.Variant.HorizonMinutes = 240
		}, MismatchTreatment, "horizon_minutes (60 vs 240) but the declared treatment is experiment"},
		{"experiment under a horizon treatment", func(m *Manifest) {
			m.Treatment = TreatmentHorizon
		}, MismatchTreatment, "experiment (control vs relative-touch) but the declared treatment is horizon"},
	}
	for _, c := range cases {
		m := compareManifest(t)
		c.edit(&m)
		_, err := Compare(context.Background(), cfg, m)
		var ie *IncompatibleError
		if !errors.As(err, &ie) {
			t.Errorf("%s: err = %v, want an IncompatibleError", c.name, err)
			continue
		}
		if len(ie.Mismatches) != 1 || ie.Mismatches[0].Kind != c.kind || !strings.Contains(err.Error(), c.kind+" mismatch: ") ||
			!strings.Contains(err.Error(), c.names) {
			t.Errorf("%s: %v\nwant one %s mismatch naming %q", c.name, err, c.kind, c.names)
		}
	}
}

// TestCompareAcceptsDifferentAdmissionsOnlyAsTheTreatment: arms whose top-N
// cuts admit different universes are refused under any other treatment,
// and compared on their own admissions -- not their intersection -- when
// admission is the treatment.
func TestCompareAcceptsDifferentAdmissionsOnlyAsTheTreatment(t *testing.T) {
	cfg := compareFixture(t)
	m := compareManifest(t)
	m.Replays = []ReplayKind{ReplayDBPrefilter}
	m.Variant = ManifestArm{Name: "top-1", HorizonMinutes: 60, TopN: 1}

	_, err := Compare(context.Background(), cfg, m)
	var ie *IncompatibleError
	if !errors.As(err, &ie) || ie.Mismatches[0].Kind != MismatchAdmission ||
		!strings.Contains(err.Error(), "admission mismatch: on db-prefilter control (top_n 3) admitted universe") ||
		!strings.Contains(err.Error(), "only when the declared treatment is admission") {
		t.Fatalf("different admissions under an experiment treatment: %v, want an admission mismatch", err)
	}

	m.Treatment = TreatmentAdmission
	got, _ := mustCompare(t, cfg, m)
	sc := got.Replays[0].Scenarios[0]
	if sc.Control.AdmissionSHA256 == sc.Variant.AdmissionSHA256 {
		t.Fatal("the arms admitted the same universe, so the fixture tests nothing")
	}
	if sc.Control.UniverseSize <= sc.Variant.UniverseSize {
		t.Errorf("universe sizes %d and %d: the wider cut should replay its own, larger universe",
			sc.Control.UniverseSize, sc.Variant.UniverseSize)
	}
	direct := directReplay(t, cfg, UniversePrefilter, "", &m.Personal)
	if !reflect.DeepEqual(sc.Control.Economics, direct.Economics) {
		t.Errorf("the control was not replayed on its own admission:\n%+v\n%+v", sc.Control.Economics, direct.Economics)
	}
}

// TestCompareRunsEveryStressScenario: with stress items declared, the pair
// runs from the declared context and then from every capacity stress
// scenario, each reported on its own.
func TestCompareRunsEveryStressScenario(t *testing.T) {
	cfg := compareFixture(t)
	m := compareManifest(t)
	m.Replays = []ReplayKind{ReplayDBTopVolume}
	m.Stress = &StressDeclaration{Items: []int64{2, 1}}
	got, _ := mustCompare(t, cfg, m)

	first := compareDecisions[0]
	want := []struct {
		name     string
		personal PersonalContext
	}{
		{"declared", PersonalContext{Gold: 8_500_000, Slots: 8}},
		{"gold-500k-slots-3", PersonalContext{Gold: 500_000, Slots: 3}},
		{"gold-500k-slots-8", PersonalContext{Gold: 500_000, Slots: 8}},
		{"gold-2m-slots-3", PersonalContext{Gold: 2_000_000, Slots: 3}},
		{"gold-2m-slots-8", PersonalContext{Gold: 2_000_000, Slots: 8}},
		{"gold-8.5m-slots-3", PersonalContext{Gold: 8_500_000, Slots: 3}},
		{"gold-8.5m-slots-8", PersonalContext{Gold: 8_500_000, Slots: 8}},
		{"gold-50m-slots-3", PersonalContext{Gold: 50_000_000, Slots: 3}},
		{"gold-50m-slots-8", PersonalContext{Gold: 50_000_000, Slots: 8}},
		{"depleted-buy-limits", PersonalContext{Gold: 8_500_000, Slots: 8,
			RecentBuys: []ContextBuy{{ItemID: 2, TS: first - 60, Units: 5000}, {ItemID: 1, TS: first - 60, Units: 5000}}}},
		{"existing-offers", PersonalContext{Gold: 8_500_000, Slots: 6,
			ActiveOffers: []ContextOffer{{ItemID: 2, IsBuy: true}, {ItemID: 1, IsBuy: true}}}},
		{"holdings", PersonalContext{Gold: 8_500_000, Slots: 8,
			Holdings: []ContextHolding{{ItemID: 2, Units: 5000}, {ItemID: 1, Units: 5000}}}},
	}
	scenarios := got.Replays[0].Scenarios
	if len(scenarios) != len(want) {
		t.Fatalf("%d scenarios, want %d", len(scenarios), len(want))
	}
	for i, w := range want {
		sc := scenarios[i]
		if sc.Name != w.name || sc.Stress != (i > 0) || !reflect.DeepEqual(sc.Personal, *w.personal.normalized()) {
			t.Errorf("scenario %d = %s stress=%t %+v, want %s %+v", i, sc.Name, sc.Stress, sc.Personal, w.name, w.personal)
		}
		if sc.Control.Economics.Slots != w.personal.Slots || sc.Variant.Economics.Slots != w.personal.Slots {
			t.Errorf("scenario %s replayed %d and %d Slots, want %d", sc.Name, sc.Control.Economics.Slots, sc.Variant.Economics.Slots, w.personal.Slots)
		}
	}
	byName := map[string]ScenarioComparison{}
	for _, sc := range scenarios {
		byName[sc.Name] = sc
	}
	// The declared context has the capacity to trade; holding or working
	// both stress items leaves only item 3, so the stress bites.
	if d, h := byName["declared"].Control.Economics, byName["holdings"].Control.Economics; d.Concentration.Items <= h.Concentration.Items {
		t.Errorf("holding the stress items traded %d items against the declared context's %d", h.Concentration.Items, d.Concentration.Items)
	}
}

// TestComparePinsRefuseADifferentInput: a pinned manifest reruns on the
// data it pinned, and on data changed only after the cutoff, but a change
// to any row through the cutoff fails its input pin.
func TestComparePinsRefuseADifferentInput(t *testing.T) {
	cfg := compareFixture(t)
	m := compareManifest(t)
	m.Replays = []ReplayKind{ReplayDBTopVolume}
	first, raw := mustCompare(t, cfg, m)
	pinned := first.Manifest

	insert := func(ts int64) {
		st, err := store.Open(cfg.DBPath)
		if err != nil {
			t.Fatal(err)
		}
		high, low := int64(500), int64(400)
		if _, err := st.InsertWindow(ts, map[int64]store.Row{4: {AvgHighPrice: &high, AvgLowPrice: &low}}); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}
	insert(compareCutoff + 300)
	if _, again := mustCompare(t, cfg, pinned); !bytes.Equal(raw, again) {
		t.Errorf("a row after the cutoff changed the pinned comparison")
	}
	insert(compareCutoff - 300)
	if _, err := Compare(context.Background(), cfg, pinned); err == nil ||
		!strings.Contains(err.Error(), "pin mismatch: input (market.db through the cutoff) is pinned as") {
		t.Errorf("a changed row before the cutoff: %v, want the input pin refused", err)
	}

	other := first.Manifest
	other.Pins = &Pins{CodeVersion: "0000000"}
	if _, err := Compare(context.Background(), cfg, other); err == nil || !strings.Contains(err.Error(), "pin mismatch: code_version") {
		t.Errorf("another build's code version: %v, want the code pin refused", err)
	}
}

// TestParseManifestRejectsMalformedInput: every malformed manifest is
// refused with what is wrong, and API replay is refused as diagnostic only.
func TestParseManifestRejectsMalformedInput(t *testing.T) {
	base := `"manifest_version": 1, "treatment": "experiment", "top_n": 3,
		"clock": {"decisions": [100], "cutoff_ts": 200},
		"execution": {"revisit": {"policy": "zero-delay"}, "holding_mark": "bid", "replay_fill_rate": 0.1},
		"personal_context": {"gold": 1, "slots": 1},
		"control": {"name": "a", "horizon_minutes": 60}, "variant": {"name": "b", "horizon_minutes": 60}`
	cases := map[string]string{
		`{` + base + `, "replays": ["db-prefilter"]}`:                                                                                "seed is required",
		`{` + base + `, "seed": 1, "replays": ["api"]}`:                                                                              `replay "api" is diagnostic only`,
		`{` + base + `, "seed": 1, "replays": ["db-prefilter"], "colour": 1}`:                                                        `unknown field "colour"`,
		`{` + base + `, "seed": 1, "replays": []}`:                                                                                   "replays must name at least one",
		`{` + base + `, "seed": 1, "replays": ["db-top-volume"], "stress": {"items": [1,2,3,4,5,6,7,8]}}`:                            "stress items must name 1 to 7 items",
		strings.Replace(`{`+base+`, "seed": 1, "replays": ["db-prefilter"]}`, `"replay_fill_rate": 0.1`, `"replay_fill_rate": 0`, 1): "replay_fill_rate must be in (0, 1]",
		strings.Replace(`{`+base+`, "seed": 1, "replays": ["db-prefilter"]}`, `[100]`, `[300]`, 1):                                   "at or after the accounting cutoff",
		strings.Replace(`{`+base+`, "seed": 1, "replays": ["db-prefilter"]}`, `"name": "b"`, `"name": "a"`, 1):                       "distinct names",
	}
	for raw, want := range cases {
		if _, err := ParseManifest([]byte(raw)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ParseManifest(%s) = %v, want %q", raw, err, want)
		}
	}
}

// TestCompareExportingKeepsTheComparisonAndExportsEachArm: exporting
// changes no comparison, and gives each arm on each replay its declared
// scenario's replay with a conservation point per decision plus the
// boundary, a decision record per decision, and the economics the
// comparison paired.
func TestCompareExportingKeepsTheComparisonAndExportsEachArm(t *testing.T) {
	cfg := compareFixture(t)
	m := compareManifest(t)
	_, plain := mustCompare(t, cfg, m)
	c, exports, err := CompareExporting(context.Background(), cfg, m)
	if err != nil {
		t.Fatalf("CompareExporting: %v", err)
	}
	if raw, err := json.Marshal(c); err != nil || !bytes.Equal(raw, plain) {
		t.Fatalf("exporting changed the comparison (%v):\n%s\n%s", err, raw, plain)
	}
	if len(exports) != 4 {
		t.Fatalf("exports = %d, want each arm on each replay", len(exports))
	}
	for i, e := range exports {
		rc := c.Replays[i/2]
		want, role := rc.Scenarios[0].Control, "control"
		if i%2 == 1 {
			want, role = rc.Scenarios[0].Variant, "variant"
		}
		if e.Replay != rc.Replay || e.Role != role || e.Arm != want.Name {
			t.Errorf("export %d is %s %s %s, want %s %s %s", i, e.Replay, e.Role, e.Arm, rc.Replay, role, want.Name)
		}
		r := e.Result
		if !reflect.DeepEqual(r.Economics, want.Economics) || *r.UniverseSHA256 != want.AdmissionSHA256 {
			t.Errorf("%s %s export economics differ from the comparison's", e.Replay, e.Arm)
		}
		if len(r.Decisions) != len(compareDecisions) || len(r.Conservation) != len(compareDecisions)+1 {
			t.Errorf("%s %s exported %d decisions and %d conservation points, want %d and %d",
				e.Replay, e.Arm, len(r.Decisions), len(r.Conservation), len(compareDecisions), len(compareDecisions)+1)
		}
	}
}

// The second market has the same extent and IDs, but new prices and a
// collection gap after the first Decision. Exercise both load orders.
func TestCompareHistoryMatchesIndependentReplays(t *testing.T) {
	cfg := compareFixture(t)
	m := compareManifest(t)
	var first map[ReplayKind]*Result
	for snapshot := 0; snapshot < 2; snapshot++ {
		if snapshot == 1 {
			cfg.DBPath = seedClockStoreHours(t, compareHours, func(r *clockRow) bool {
				if r.ts > compareDecisions[0] {
					r.low *= 2
					r.high *= 2
					return r.ts != compareDecisions[0]+600
				}
				return true
			})
		}
		tier, err := cfg.TierConfig(60)
		if err != nil {
			t.Fatal(err)
		}
		independent := make(map[ReplayKind]*Result)
		for kind, mode := range map[ReplayKind]UniverseMode{ReplayDBPrefilter: UniversePrefilter, ReplayDBTopVolume: UniverseTopVolume} {
			direct, err := Run(context.Background(), tier, Options{
				Source: SourceDB, Universe: mode, TopN: 3, RankByScore: true,
				Schedule:    &Schedule{Decisions: compareDecisions, CutoffTS: compareCutoff, Revisit: &RevisitSchedule{EverySeconds: 1800}},
				HoldingMark: MarkBid, ReplayFillRate: 0.1, Personal: &m.Personal, ExportConservation: true, ExportDecisions: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			independent[kind] = direct
		}
		for order := 0; order < 2; order++ {
			slices.Reverse(m.Replays)
			_, exports, err := CompareExporting(context.Background(), cfg, m)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range exports {
				if e.Role != "control" {
					continue
				}
				if !reflect.DeepEqual(e.Result, independent[e.Replay]) {
					t.Errorf("%s control differs from independent replay on snapshot %d, order %d", e.Replay, snapshot, order)
				}
				if first != nil && !reflect.DeepEqual(selectionsThrough(e.Result, compareDecisions[0]), selectionsThrough(first[e.Replay], compareDecisions[0])) {
					t.Errorf("%s first Decision changed with later prices", e.Replay)
				}
			}
		}
		first = independent
	}
}

// Reset blocks have earlier accounting cutoffs than the full comparison.
// Replaying one after warming full history must produce the same outcomes
// and exports even when the later market contains different prices or gaps.
func TestSharedHistoryHonorsBlockCutoff(t *testing.T) {
	cfg := compareFixture(t)
	tier, err := cfg.TierConfig(60)
	if err != nil {
		t.Fatal(err)
	}
	m := compareManifest(t)
	block := m.Clock.schedule(m.Execution)
	block.Decisions = block.Decisions[:2]
	block.CutoffTS = compareDecisions[1] + 1800
	laterDB := seedClockStoreHours(t, compareHours, func(r *clockRow) bool {
		if r.ts > block.CutoffTS {
			r.high *= 10
			r.low *= 10
			return r.ts != block.CutoffTS+300
		}
		return true
	})
	for name, mode := range map[string]UniverseMode{"prefilter": UniversePrefilter, "top-volume": UniverseTopVolume} {
		t.Run(name, func(t *testing.T) {
			run := func(dbPath string, schedule *Schedule, shared *comparisonInputs) *Result {
				t.Helper()
				settings := *tier
				settings.DBPath = dbPath
				result, err := Run(context.Background(), &settings, Options{
					Source: SourceDB, Universe: mode, TopN: 3, RankByScore: true,
					Schedule: schedule, Personal: &m.Personal, HoldingMark: MarkBid, ReplayFillRate: 0.1,
					ExportDecisions: true, ExportConservation: true, shared: shared,
				})
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			want := run(tier.DBPath, block, nil)
			if want.Economics.OccupiedSlotHours == 0 {
				t.Fatal("block did not exercise Offer outcomes")
			}
			for _, dbPath := range []string{tier.DBPath, laterDB} {
				shared := &comparisonInputs{}
				run(dbPath, m.Clock.schedule(m.Execution), shared)
				if got := run(dbPath, block, shared); !reflect.DeepEqual(got, want) {
					t.Error("block replay with longer cached history differs from the independent block")
				}
			}
		})
	}
}

// With three candidates vying for two places, the excluded item's
// replacement must come from outside the original cut. The single block
// lets us compare the pooled result with two independent replay totals.
func TestCompareReplacesExcludedItemBeforeAdmissionCut(t *testing.T) {
	serveClockMapping(t)
	cfg := clockCfg(t, seedClockStoreHours(t, 175, nil), 0.5, 0.5)
	var decisions []int64
	for ts := compareDecisions[0]; ts < compareDecisions[0]+4*3600; ts += 1800 {
		decisions = append(decisions, ts)
	}
	cutoff := compareDecisions[0] + 6*3600
	m := compareManifest(t)
	m.TopN = 2
	m.Variant.Experiment = "wide-grid"
	m.Clock = ManifestClock{Decisions: decisions, CutoffTS: cutoff}
	m.Execution.Revisit = ManifestRevisit{Policy: RevisitZeroDelay}
	m.Temporal = &TemporalDeclaration{StateProtocol: StateReset, Blocks: []TemporalBlock{{Name: "dev", Role: BlockDevelopment, StartTS: compareDecisions[0], EndTS: cutoff}}}
	tier, err := cfg.TierConfig(60)
	if err != nil {
		t.Fatal(err)
	}
	report, _, err := CompareExporting(context.Background(), cfg, m)
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range report.Temporal.Replays {
		mode := UniverseTopVolume
		if tr.Replay == ReplayDBPrefilter {
			mode = UniversePrefilter
		}
		c := tr.Summaries[0].Concentration
		if c.Without == nil {
			t.Fatalf("%s: fixture did not trigger concentration", tr.Replay)
		}
		var totals [2]Economics
		for i, arm := range []ManifestArm{m.Control, m.Variant} {
			exp, _ := evaluate.ParseExperiment(arm.Experiment)
			direct, err := Run(context.Background(), tier, Options{
				Source: SourceDB, Universe: mode, TopN: 2, Schedule: &Schedule{Decisions: decisions, CutoffTS: cutoff},
				HoldingMark: MarkBid, ReplayFillRate: 0.1, Personal: &m.Personal, RankByScore: true,
				Experiment: exp, ExcludeItemIDs: []int64{c.TopItemID}, ExportDecisions: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range direct.Decisions {
				if d.Admitted != 2 {
					t.Fatalf("%s: expected two remaining items after excluding %d, got %d", tr.Replay, c.TopItemID, d.Admitted)
				}
			}
			totals[i] = direct.Economics
		}
		if c.Without.SoldProfitGP != totals[1].SoldProfitGP-totals[0].SoldProfitGP || c.Without.CapitalGPHours != totals[1].CapitalGPHours-totals[0].CapitalGPHours {
			t.Errorf("%s exclusion of item %d differs from independent replays: %+v", tr.Replay, c.TopItemID, *c.Without)
		}
	}
}

// A changed profile must be applied even when the market, clock and
// mapping are unchanged.
func TestCompareAdmissionProfile(t *testing.T) {
	cfg := compareFixture(t)
	m := compareManifest(t)
	m.Replays = []ReplayKind{ReplayDBPrefilter}
	m.Clock.Decisions = []int64{compareDecisions[0], compareDecisions[2]}
	before, _ := mustCompare(t, cfg, m)
	cfg.BlacklistIDs = []int64{1}
	after, exports, err := CompareExporting(context.Background(), cfg, m)
	if err != nil {
		t.Fatal(err)
	}
	if before.Replays[0].Scenarios[0].Control.AdmissionSHA256 == after.Replays[0].Scenarios[0].Control.AdmissionSHA256 {
		t.Fatal("changed blacklist left the admitted universe unchanged")
	}
	for _, a := range exports {
		if a.Result.Admission.Epochs != 3 {
			t.Fatalf("%s: lost the intervening hourly epoch", a.Arm)
		}
		for _, d := range a.Result.Decisions {
			i := slices.IndexFunc(d.Items, func(item DecisionItem) bool { return item.ItemID == 1 })
			if i < 0 || d.Items[i].Admission != AdmissionRejected || d.Items[i].AdmissionReason == "" {
				t.Fatalf("%s: missing rejection for blacklisted item at %d", a.Arm, d.TS)
			}
		}
	}
}

// Both calls in each order use one comparison's schedule cache. Only
// exported schedules carry the ranks and reasons needed by Decisions.
func TestSharedAdmissionExportOrder(t *testing.T) {
	cfg, err := compareFixture(t).TierConfig(60)
	if err != nil {
		t.Fatal(err)
	}
	cfg.BlacklistIDs = []int64{1}
	m := compareManifest(t)
	for name, mode := range map[string]UniverseMode{"prefilter": UniversePrefilter, "top-volume": UniverseTopVolume} {
		t.Run(name, func(t *testing.T) {
			run := func(shared *comparisonInputs, export bool) *Result {
				t.Helper()
				result, err := Run(context.Background(), cfg, Options{
					Source: SourceDB, Universe: mode, TopN: 2, RankByScore: true,
					Schedule: m.Clock.schedule(m.Execution), ExportDecisions: export, shared: shared,
				})
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			plain, exported := run(nil, false), run(nil, true)
			if len(exported.Decisions) != len(m.Clock.Decisions) {
				t.Fatal("independent export did not cover the decision clock")
			}
			for _, first := range []bool{false, true} {
				shared := &comparisonInputs{}
				for _, export := range []bool{first, !first} {
					got := run(shared, export)
					want := plain
					if export {
						want = exported
					} else if len(got.Decisions) != 0 {
						t.Errorf("plain replay exported %d Decisions", len(got.Decisions))
					}
					if !reflect.DeepEqual(got, want) {
						t.Errorf("export first=%t, export=%t: replay differs from independent run", first, export)
					}
				}
			}
		})
	}
}

// Compare runs the declared scenario first. Replay the same scenarios in
// reverse with one evaluation cache per arm and replay kind, and compare
// both orders with independent Portfolios and uncached evaluations.
func TestStressAllocationsMatchIndependentComparisons(t *testing.T) {
	cfg := compareFixture(t)
	m := compareManifest(t)
	m.Variant.Name, m.Variant.Experiment = "live-rerank", "live-rerank"
	m.Stress = &StressDeclaration{Items: []int64{1, 2}}
	got, exports, err := CompareExporting(context.Background(), cfg, m)
	if err != nil {
		t.Fatal(err)
	}

	tier, err := cfg.TierConfig(60)
	if err != nil {
		t.Fatal(err)
	}
	shared := &comparisonInputs{}
	evaluations := make([]scenarioEvaluations, len(exports))
	m.Stress = nil
	for i := len(got.Replays[0].Scenarios) - 1; i >= 0; i-- {
		m.Personal = got.Replays[0].Scenarios[i].Personal
		clean, arms, err := CompareExporting(context.Background(), cfg, m)
		if err != nil {
			t.Fatal(err)
		}
		for j, replay := range got.Replays {
			sc := replay.Scenarios[i]
			want := clean.Replays[j].Scenarios[0]
			if !reflect.DeepEqual(sc.Control, want.Control) || !reflect.DeepEqual(sc.Variant, want.Variant) {
				t.Errorf("%s %s outcomes changed when other scenarios ran", replay.Replay, sc.Name)
			}
		}
		if i == 0 && !bytes.Equal(mustJSON(t, exports), mustJSON(t, arms)) {
			t.Error("stress scenarios changed the declared Decision or conservation exports")
		}
		for j, independent := range arms {
			manifestArm := m.Control
			if independent.Role == "variant" {
				manifestArm = m.Variant
			}
			exp, err := evaluate.ParseExperiment(manifestArm.Experiment)
			if err != nil {
				t.Fatal(err)
			}
			terms, err := m.terms(manifestArm)
			if err != nil {
				t.Fatal(err)
			}
			arm := compareArm{arm: manifestArm, cfg: tier, exp: exp, topN: m.TopN,
				shared: shared, evaluations: &evaluations[j]}
			reversed, err := arm.run(context.Background(), independent.Replay, terms, i == 0)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(armOutcome(independent.Arm, reversed), armOutcome(independent.Arm, independent.Result)) {
				t.Errorf("%s %s scenario %d: reversed shared replay changed arm outcome", independent.Replay, independent.Role, i)
			}
			if i == 0 && !bytes.Equal(mustJSON(t, reversed), mustJSON(t, independent.Result)) {
				t.Errorf("%s %s: reversed scenario order changed declared arm export", independent.Replay, independent.Role)
			}
		}
	}
}

func TestStressComparisonDoesNotCarryEvaluationsAcrossInputs(t *testing.T) {
	cfg := compareFixture(t)
	m := compareManifest(t)
	m.Replays = []ReplayKind{ReplayDBTopVolume}
	m.Stress = &StressDeclaration{Items: []int64{1}}
	base, original, err := CompareExporting(context.Background(), cfg, m)
	if err != nil {
		t.Fatal(err)
	}
	pinned := base.Manifest
	pinned.Pins.Prediction.BuyQueueShare /= 2
	if _, err := Compare(context.Background(), cfg, pinned); err == nil || !strings.Contains(err.Error(), "prediction") {
		t.Errorf("changed prediction pin: %v", err)
	}

	for _, change := range []string{"floor", "history", "tier"} {
		t.Run(change, func(t *testing.T) {
			next, settings := m, *cfg
			previous := original[1]
			switch change {
			case "floor":
				settings.MinProfitPerSlot = 1_000_000_000
			case "history":
				settings.DBPath = seedClockStoreHours(t, compareHours, func(r *clockRow) bool {
					if r.itemID == 1 && r.ts < compareDecisions[0] {
						r.high, r.low = 1000, 1000
					}
					return true
				})
			case "tier":
				previous = original[0]
				next.Treatment = TreatmentHorizon
				next.Variant = ManifestArm{Name: "short", HorizonMinutes: 30}
			}
			_, got, err := CompareExporting(context.Background(), &settings, next)
			if err != nil {
				t.Fatal(err)
			}
			next.Stress = nil
			_, clean, err := CompareExporting(context.Background(), &settings, next)
			if err != nil {
				t.Fatal(err)
			}
			if reflect.DeepEqual(clean[1].Result.Decisions, previous.Result.Decisions) {
				t.Fatal("fixture did not change the variant Decisions")
			}
			if !bytes.Equal(mustJSON(t, got), mustJSON(t, clean)) {
				t.Error("stress exports differ from an independent replay of the new inputs")
			}
		})
	}
}
