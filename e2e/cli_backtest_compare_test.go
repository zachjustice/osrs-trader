package e2e

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// The comparison runs on the shadow-audit market: Fire, Air, Chaos and
// Earth runes pass the Prefilter, so a top-N of 3 truncates one and a top-N
// of 1 admits a different universe. Three hourly decisions follow the
// 168-hour admission window, and outcomes count through two hours after
// the last.
var (
	compareDecisionsTS = []int64{shadowBase + 168*3600, shadowBase + 169*3600, shadowBase + 170*3600}
	compareCutoffTS    = shadowBase + 172*3600
)

// compareManifestJSON pairs the control with joint-paths under manual
// revisits; variantExtra is spliced into the variant arm and topExtra into
// the manifest.
func compareManifestJSON(topExtra, variantExtra string) string {
	return fmt.Sprintf(`{
		"manifest_version": 1, "seed": 545, "treatment": "experiment",
		"replays": ["db-prefilter", "db-top-volume"], "top_n": 3,
		"clock": {"decisions": [%d, %d, %d], "cutoff_ts": %d},
		"execution": {"revisit": {"policy": "manual", "every_seconds": 1800}, "holding_mark": "bid", "replay_fill_rate": 0.1},
		"personal_context": {"gold": 8500000, "slots": 8},
		"control": {"name": "control", "horizon_minutes": 120},
		"variant": {"name": "joint-paths", "horizon_minutes": 120, "experiment": "joint-paths"%s}%s
	}`, compareDecisionsTS[0], compareDecisionsTS[1], compareDecisionsTS[2], compareCutoffTS, variantExtra, topExtra)
}

type compareJSONArm struct {
	Name            string                `json:"name"`
	AdmissionSHA256 string                `json:"admission_sha256"`
	UniverseSize    int                   `json:"universe_size"`
	Economics       backtestJSONEconomics `json:"economics"`
}

type compareJSONDifference struct {
	SoldProfitGP               float64  `json:"sold_profit_gp"`
	ValuationInclusiveProfitGP *float64 `json:"valuation_inclusive_profit_gp"`
	OccupiedSlotHours          float64  `json:"occupied_slot_hours"`
	IdleSlotHours              float64  `json:"idle_slot_hours"`
	RealizedGPPerSlotHour      *float64 `json:"realized_gp_per_slot_hour"`
	CapitalGPHours             float64  `json:"capital_gp_hours"`
	OutstandingCostGP          int64    `json:"outstanding_cost_gp"`
}

type compareJSONReport struct {
	Version  int             `json:"comparison_version"`
	Manifest json.RawMessage `json:"manifest"`
	Basis    string          `json:"basis"`
	Replays  []struct {
		Replay    string `json:"replay"`
		Role      string `json:"role"`
		Scenarios []struct {
			Name       string                `json:"name"`
			Control    compareJSONArm        `json:"control"`
			Variant    compareJSONArm        `json:"variant"`
			Difference compareJSONDifference `json:"difference"`
		} `json:"scenarios"`
	} `json:"replays"`
}

type compareJSONManifest struct {
	Seed  int64 `json:"seed"`
	Clock struct {
		Decisions []int64 `json:"decisions"`
		CutoffTS  int64   `json:"cutoff_ts"`
		SHA256    string  `json:"sha256"`
	} `json:"clock"`
	Pins struct {
		CodeVersion  string `json:"code_version"`
		SchemaSHA256 string `json:"schema_sha256"`
		Input        struct {
			SHA256 string `json:"sha256"`
			Rows   int    `json:"rows"`
			LastTS int64  `json:"last_ts"`
		} `json:"input"`
		Mapping struct {
			Items  int    `json:"items"`
			SHA256 string `json:"sha256"`
		} `json:"mapping"`
		TaxRules struct {
			SHA256 string `json:"sha256"`
		} `json:"tax_rules"`
		Prediction struct {
			BuyQueueShare  float64 `json:"buy_queue_share"`
			SellQueueShare float64 `json:"sell_queue_share"`
		} `json:"prediction"`
		Admission []struct {
			Replay string `json:"replay"`
			Arm    string `json:"arm"`
			SHA256 string `json:"sha256"`
		} `json:"admission"`
	} `json:"pins"`
	Variant struct {
		Profile *struct {
			Experiment *struct {
				Name string `json:"name"`
			} `json:"experiment"`
		} `json:"profile"`
	} `json:"variant"`
}

func compareWorkdir(t *testing.T) (*harness.Workdir, *harness.FakeWiki, float64) {
	t.Helper()
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	minProfit, minMargin := int64(100), 0.0
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{MinProfitPerSlot: &minProfit, MinNetMargin: &minMargin, TradeHorizonMinutes: []int{120}})
	w.SeedMarket(t, shadowMarket())
	return w, fw, float64(shadowBase + shadowNowHrs*3600)
}

// TestBacktestCompare: `flip backtest compare --manifest` reads a manifest,
// replays both arms on the primary prefilter replay and the top-volume
// sensitivity control, and reports paired differences that are variant
// minus control of each arm's aggregate totals. The same manifest gives
// byte-identical output, the pinned manifest it reports gives it again,
// and each arm's economics are the plain backtest's under the same terms.
func TestBacktestCompare(t *testing.T) {
	t.Parallel()
	w, fw, now := compareWorkdir(t)
	path := writePersonalContext(t, w, "manifest.json", compareManifestJSON("", ""))
	first := w.MustRun(t, fw.BaseURL(), now, "backtest", "compare", "--manifest", path, "--json").Stdout
	if again := w.MustRun(t, fw.BaseURL(), now, "backtest", "compare", "--manifest", path, "--json").Stdout; again != first {
		t.Fatalf("the same manifest gave different output:\n%s\n%s", first, again)
	}
	var got compareJSONReport
	if err := json.Unmarshal([]byte(first), &got); err != nil {
		t.Fatalf("compare --json: invalid JSON: %v\n%s", err, first)
	}
	if got.Version != 1 || !strings.Contains(got.Basis, "variant minus control") || !strings.Contains(got.Basis, "no percentage") {
		t.Errorf("comparison version %d basis %q", got.Version, got.Basis)
	}
	if len(got.Replays) != 2 || got.Replays[0].Replay != "db-prefilter" || got.Replays[0].Role != "primary" ||
		got.Replays[1].Replay != "db-top-volume" || got.Replays[1].Role != "sensitivity-control" {
		t.Fatalf("replays = %+v, want the primary prefilter replay then the top-volume sensitivity control", got.Replays)
	}
	traded := false
	for _, rc := range got.Replays {
		if len(rc.Scenarios) != 1 || rc.Scenarios[0].Name != "declared" {
			t.Fatalf("%s scenarios = %+v, want only the declared context", rc.Replay, rc.Scenarios)
		}
		sc := rc.Scenarios[0]
		c, v, d := sc.Control.Economics, sc.Variant.Economics, sc.Difference
		traded = traded || c.OccupiedSlotHours > 0 || v.OccupiedSlotHours > 0
		if !nearGP(d.SoldProfitGP, v.SoldProfitGP-c.SoldProfitGP) || !nearGP(d.OccupiedSlotHours, v.OccupiedSlotHours-c.OccupiedSlotHours) ||
			!nearGP(d.CapitalGPHours, v.CapitalGPHours-c.CapitalGPHours) || d.OutstandingCostGP != v.Terminal.CostGP-c.Terminal.CostGP {
			t.Errorf("%s difference %+v is not variant minus control of %+v and %+v", rc.Replay, d, v, c)
		}
		if c.OccupiedSlotHours > 0 && v.OccupiedSlotHours > 0 {
			want := v.SoldProfitGP/v.OccupiedSlotHours - c.SoldProfitGP/c.OccupiedSlotHours
			if d.RealizedGPPerSlotHour == nil || !nearGP(*d.RealizedGPPerSlotHour, want) {
				t.Errorf("%s realized gp/slot-hr difference = %v, want %v from the arms' totals", rc.Replay, d.RealizedGPPerSlotHour, want)
			}
		}
		if c.Slots != 8 || c.PeriodStartTS != compareDecisionsTS[0] || c.PeriodEndTS != compareCutoffTS || v.PeriodEndTS != compareCutoffTS {
			t.Errorf("%s period %d..%d slots %d, want the manifest's", rc.Replay, c.PeriodStartTS, c.PeriodEndTS, c.Slots)
		}
	}
	if !traded {
		t.Fatal("no arm occupied a Slot, so the comparison measures nothing")
	}
	if got.Replays[0].Scenarios[0].Difference.SoldProfitGP == 0 {
		t.Fatal("the arms sold the same on the primary replay, so the difference checks prove nothing")
	}

	var pinned compareJSONManifest
	if err := json.Unmarshal(got.Manifest, &pinned); err != nil {
		t.Fatal(err)
	}
	p := pinned.Pins
	if pinned.Seed != 545 || len(pinned.Clock.Decisions) != 3 || pinned.Clock.CutoffTS != compareCutoffTS || pinned.Clock.SHA256 == "" ||
		p.CodeVersion == "" || p.SchemaSHA256 == "" || p.Input.SHA256 == "" || p.Input.Rows == 0 || p.Input.LastTS > compareCutoffTS ||
		p.Mapping.Items == 0 || p.TaxRules.SHA256 == "" || p.Prediction.BuyQueueShare == 0 || len(p.Admission) != 4 {
		t.Errorf("pinned manifest = %s", got.Manifest)
	}
	if pinned.Variant.Profile == nil || pinned.Variant.Profile.Experiment == nil || pinned.Variant.Profile.Experiment.Name != "joint-paths" {
		t.Errorf("variant profile = %s", got.Manifest)
	}
	pinnedPath := writePersonalContext(t, w, "pinned.json", string(got.Manifest))
	if fromPinned := w.MustRun(t, fw.BaseURL(), now, "backtest", "compare", "--manifest", pinnedPath, "--json").Stdout; fromPinned != first {
		t.Errorf("the pinned manifest gave different output:\n%s\n%s", first, fromPinned)
	}

	// The control on the primary replay is the plain controlled backtest.
	ctx := writePersonalContext(t, w, "ctx.json", `{"gold": 8500000, "slots": 8}`)
	decisions := fmt.Sprintf("%d,%d,%d", compareDecisionsTS[0], compareDecisionsTS[1], compareDecisionsTS[2])
	plain := decodeEconomicsReportOnly(t, w.MustRun(t, fw.BaseURL(), now, "backtest", "--source", "db", "--universe", "prefilter",
		"--top-n", "3", "--decision-ts", decisions, "--cutoff-ts", fmt.Sprint(compareCutoffTS),
		"--revisit-policy", "manual", "--revisit-every", "30m", "--personal-context", ctx, "--json").Stdout)
	if c := got.Replays[0].Scenarios[0].Control.Economics; !nearGP(c.SoldProfitGP, plain.SoldProfitGP) ||
		!nearGP(c.OccupiedSlotHours, plain.OccupiedSlotHours) || !nearGP(c.CapitalGPHours, plain.CapitalGPHours) {
		t.Errorf("the compared control %+v differs from the plain backtest %+v", c, plain)
	}

	text := w.MustRun(t, fw.BaseURL(), now, "backtest", "compare", "--manifest", path).Stdout
	for _, want := range []string{
		"Comparison v1 (manifest v1, economics v1)   seed: 545   treatment: experiment   control: control   variant: joint-paths",
		fmt.Sprintf("Clock: 3 decisions (%d..%d)   cutoff: %d   SHA-256: %s", compareDecisionsTS[0], compareDecisionsTS[2], compareCutoffTS, pinned.Clock.SHA256),
		"Execution: revisits manual every 30m0s offset 0s   holding mark: bid   replay fill rate: 0.1 (independent of the prediction queue shares",
		"Input: market.db through the cutoff, ",
		"Paired differences: variant minus control",
		"Replay db-prefilter (primary)", "Replay db-top-volume (sensitivity-control)",
		"  Scenario declared: gold 8,500,000   free slots: 8",
		"    difference: sold profit ",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text report lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "%") {
		t.Errorf("the text report prints a percentage:\n%s", text)
	}
}

func decodeEconomicsReportOnly(t *testing.T, stdout string) backtestJSONEconomics {
	t.Helper()
	got, _ := decodeEconomicsReport(t, stdout)
	return got.Economics
}

// TestBacktestCompareRejections: a pair that does not share its clock,
// boundary, resources or execution, a different admission under a
// non-admission treatment, an API replay and a missing manifest are each
// refused with the mismatch named and no report.
func TestBacktestCompareRejections(t *testing.T) {
	t.Parallel()
	w, fw, now := compareWorkdir(t)
	clock := func(cutoff int64, last int64) string {
		return fmt.Sprintf(`, "clock": {"decisions": [%d, %d, %d], "cutoff_ts": %d}`,
			compareDecisionsTS[0], compareDecisionsTS[1], last, cutoff)
	}
	cases := []struct {
		name, manifest, want string
	}{
		{"decision clock", compareManifestJSON("", clock(compareCutoffTS, compareDecisionsTS[2]+1800)),
			"decision clock mismatch: control decides at 3 timestamps"},
		{"boundary", compareManifestJSON("", clock(compareCutoffTS-3600, compareDecisionsTS[2])),
			fmt.Sprintf("boundary mismatch: control's accounting cutoff is %d and joint-paths's is %d", compareCutoffTS, compareCutoffTS-3600)},
		{"resources", compareManifestJSON("", `, "personal_context": {"gold": 500000, "slots": 3}`),
			"resources mismatch: the initial Personal contexts differ in gold (8500000 vs 500000), slots (8 vs 3)"},
		{"execution", compareManifestJSON("", `, "execution": {"revisit": {"policy": "zero-delay"}, "holding_mark": "bid", "replay_fill_rate": 0.1}`),
			"execution assumption mismatch: revisit policy (manual every 1800s offset 0s vs zero-delay)"},
		{"admission", compareManifestJSON("", `, "top_n": 1`),
			"admission mismatch: on db-prefilter control (top_n 3) admitted universe"},
		{"api replay", strings.Replace(compareManifestJSON("", ""), `"replays": ["db-prefilter", "db-top-volume"]`, `"replays": ["api"]`, 1),
			`replay "api" is diagnostic only`},
	}
	for i, c := range cases {
		path := writePersonalContext(t, w, fmt.Sprintf("bad%d.json", i), c.manifest)
		res := w.Run(t, fw.BaseURL(), now, "backtest", "compare", "--manifest", path, "--json")
		if res.ExitCode != 1 || !strings.Contains(res.Stderr, c.want) || strings.TrimSpace(res.Stdout) != "" {
			t.Errorf("%s: exit %d, want 1 with %q and no report\nstdout:%s\nstderr:%s", c.name, res.ExitCode, c.want, res.Stdout, res.Stderr)
		}
	}

	// The same different admission is the comparison when it is the treatment.
	path := writePersonalContext(t, w, "admission.json",
		strings.Replace(compareManifestJSON("", `, "top_n": 1`), `"treatment": "experiment"`, `"treatment": "admission"`, 1))
	res := w.Run(t, fw.BaseURL(), now, "backtest", "compare", "--manifest", path, "--json")
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, "treatment mismatch: the arms differ in experiment") {
		t.Errorf("an experiment difference under an admission treatment: exit %d stderr %s", res.ExitCode, res.Stderr)
	}
	path = writePersonalContext(t, w, "admission-only.json",
		strings.Replace(strings.Replace(compareManifestJSON("", `, "top_n": 1`), `"treatment": "experiment"`, `"treatment": "admission"`, 1),
			`, "experiment": "joint-paths"`, "", 1))
	var got compareJSONReport
	if err := json.Unmarshal([]byte(w.MustRun(t, fw.BaseURL(), now, "backtest", "compare", "--manifest", path, "--json").Stdout), &got); err != nil {
		t.Fatal(err)
	}
	if sc := got.Replays[0].Scenarios[0]; sc.Control.AdmissionSHA256 == sc.Variant.AdmissionSHA256 || sc.Variant.UniverseSize >= sc.Control.UniverseSize {
		t.Errorf("an admission treatment compared %+v and %+v, want each arm on its own universe", sc.Control, sc.Variant)
	}

	missing := w.Run(t, fw.BaseURL(), now, "backtest", "compare")
	if missing.ExitCode != 1 || !strings.Contains(missing.Stderr, "--manifest is required") {
		t.Errorf("no manifest: exit %d stderr %s", missing.ExitCode, missing.Stderr)
	}
}
