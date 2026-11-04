package e2e

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// The temporal comparison decides hourly from 30h to 69h of the
// shadow-audit market on the top-volume replay, under manual revisits every
// 30 minutes at the 120-minute tier: a label spans the one-hour buy and
// sell windows plus two hours of revisit lags, four hours in all. Four
// ten-hour blocks -- train, two development and held-out -- are too few
// for an interval.
const (
	temporalE2EStart  = shadowBase + 30*3600
	temporalE2ECutoff = shadowBase + 72*3600
)

func temporalE2EBlock(name, role string, fromHour int64) string {
	return fmt.Sprintf(`{"name": %q, "role": %q, "start_ts": %d, "end_ts": %d}`,
		name, role, shadowBase+fromHour*3600, shadowBase+(fromHour+10)*3600)
}

// temporalManifestE2E is the temporal comparison's manifest; blocks
// replaces its block list when non-empty, temporalExtra is spliced into its
// temporal declaration and variantExtra into the variant arm.
func temporalManifestE2E(blocks, temporalExtra, variantExtra string) string {
	if blocks == "" {
		blocks = strings.Join([]string{temporalE2EBlock("train", "train", 30), temporalE2EBlock("dev-1", "development", 40),
			temporalE2EBlock("dev-2", "development", 50), temporalE2EBlock("held-out", "held-out", 60)}, ", ")
	}
	return fmt.Sprintf(`{
		"manifest_version": 1, "seed": 546, "treatment": "experiment",
		"replays": ["db-top-volume"], "top_n": 3,
		"clock": {"start_ts": %d, "step_seconds": 3600, "count": 40, "cutoff_ts": %d},
		"execution": {"revisit": {"policy": "manual", "every_seconds": 1800}, "holding_mark": "bid", "replay_fill_rate": 0.1},
		"personal_context": {"gold": 8500000, "slots": 8},
		"temporal": {"blocks": [%s], "state_protocol": "reset"%s},
		"control": {"name": "control", "horizon_minutes": 120, "fit_blocks": ["train"]},
		"variant": {"name": "joint-paths", "horizon_minutes": 120, "experiment": "joint-paths"%s}
	}`, temporalE2EStart, temporalE2ECutoff, blocks, temporalExtra, variantExtra)
}

type temporalJSONPooled struct {
	SoldProfitGP          float64  `json:"sold_profit_gp"`
	OccupiedSlotHours     float64  `json:"occupied_slot_hours"`
	RealizedGPPerSlotHour *float64 `json:"realized_gp_per_slot_hour"`
}

type temporalJSONReport struct {
	Manifest json.RawMessage `json:"manifest"`
	Temporal *struct {
		StateProtocol string `json:"state_protocol"`
		LabelSpans    []struct {
			Arm     string `json:"arm"`
			Seconds int64  `json:"seconds"`
		} `json:"label_spans"`
		EmbargoSeconds int64 `json:"embargo_seconds"`
		MinBlocks      int   `json:"min_blocks"`
		Replays        []struct {
			Replay string `json:"replay"`
			Blocks []struct {
				Name      string  `json:"name"`
				Role      string  `json:"role"`
				StartTS   int64   `json:"start_ts"`
				EndTS     int64   `json:"end_ts"`
				Decisions []int64 `json:"decisions"`
				Embargoed []int64 `json:"embargoed"`
				Control   *struct {
					Economics backtestJSONEconomics `json:"economics"`
				} `json:"control"`
				Variant *struct {
					Economics backtestJSONEconomics `json:"economics"`
				} `json:"variant"`
			} `json:"blocks"`
			Summaries []struct {
				Role       string             `json:"role"`
				Blocks     []string           `json:"blocks"`
				Control    temporalJSONPooled `json:"control"`
				Variant    temporalJSONPooled `json:"variant"`
				Difference temporalJSONPooled `json:"difference"`
				Sampling   struct {
					Blocks       int              `json:"blocks"`
					Insufficient string           `json:"insufficient"`
					SoldProfitGP *json.RawMessage `json:"sold_profit_gp"`
					Rate         *json.RawMessage `json:"realized_gp_per_slot_hour"`
				} `json:"sampling"`
				Concentration struct {
					Note        string              `json:"note"`
					Unavailable string              `json:"unavailable"`
					TopItemID   int64               `json:"top_item_id"`
					Without     *temporalJSONPooled `json:"without"`
				} `json:"concentration"`
				Censoring *json.RawMessage `json:"censoring"`
			} `json:"summaries"`
		} `json:"replays"`
	} `json:"temporal"`
}

// TestBacktestCompareTemporalBlocks: a manifest's declared train,
// development and held-out blocks are each replayed as a pair, the last
// four hours of every block embargoed because a label spans four hours;
// the development and held-out roles pool their blocks from aggregate
// totals and, with too few blocks, report insufficient evidence instead of
// an interval, beside the item concentration sensitivity and censoring.
// The pinned manifest records the embargo and reruns identically.
func TestBacktestCompareTemporalBlocks(t *testing.T) {
	t.Parallel()
	w, fw, now := compareWorkdir(t)
	path := writePersonalContext(t, w, "temporal.json", temporalManifestE2E("", "", ""))
	first := w.MustRun(t, fw.BaseURL(), now, "backtest", "compare", "--manifest", path, "--json").Stdout
	var got temporalJSONReport
	if err := json.Unmarshal([]byte(first), &got); err != nil {
		t.Fatalf("compare --json: invalid JSON: %v\n%s", err, first)
	}
	tc := got.Temporal
	if tc == nil || tc.StateProtocol != "reset" || tc.EmbargoSeconds != 4*3600 || tc.MinBlocks != 8 || len(tc.Replays) != 1 {
		t.Fatalf("temporal = %+v", tc)
	}
	for _, s := range tc.LabelSpans {
		if s.Seconds != 4*3600 {
			t.Errorf("label span %+v, want 4h: 1h buy + 1h sell + 2h of revisit lags", s)
		}
	}
	tr := tc.Replays[0]
	if tr.Replay != "db-top-volume" || len(tr.Blocks) != 4 {
		t.Fatalf("temporal replay = %+v", tr)
	}
	traded := false
	for i, b := range tr.Blocks {
		from := shadowBase + int64(30+10*i)*3600
		var decisions, embargoed []int64
		for h := range int64(10) {
			if h <= 6 {
				decisions = append(decisions, from+h*3600)
			} else {
				embargoed = append(embargoed, from+h*3600)
			}
		}
		if b.StartTS != from || b.EndTS != from+10*3600 || !reflect.DeepEqual(b.Decisions, decisions) || !reflect.DeepEqual(b.Embargoed, embargoed) {
			t.Errorf("block %s %d..%d decides at %v and embargoes %v, want %v and %v", b.Name, b.StartTS, b.EndTS, b.Decisions, b.Embargoed, decisions, embargoed)
		}
		if b.Control == nil || b.Variant == nil {
			t.Fatalf("block %s has no replay", b.Name)
		}
		c := b.Control.Economics
		if c.PeriodStartTS != from || c.PeriodEndTS != b.EndTS || c.Slots != 8 {
			t.Errorf("block %s control period %d..%d with %d slots, want the block from the declared context", b.Name, c.PeriodStartTS, c.PeriodEndTS, c.Slots)
		}
		traded = traded || c.OccupiedSlotHours > 0 || b.Variant.Economics.OccupiedSlotHours > 0
	}
	if !traded {
		t.Fatal("no block occupied a Slot, so the temporal comparison measures nothing")
	}

	if len(tr.Summaries) != 2 || tr.Summaries[0].Role != "development" || tr.Summaries[1].Role != "held-out" {
		t.Fatalf("summaries = %+v, want development then held-out", tr.Summaries)
	}
	for i, s := range tr.Summaries {
		blocks := []int{1, 2}
		if i == 1 {
			blocks = []int{3}
		}
		var cs, co, vs, vo float64
		for _, j := range blocks {
			c, v := tr.Blocks[j].Control.Economics, tr.Blocks[j].Variant.Economics
			cs, co, vs, vo = cs+c.SoldProfitGP, co+c.OccupiedSlotHours, vs+v.SoldProfitGP, vo+v.OccupiedSlotHours
		}
		if !nearGP(s.Control.SoldProfitGP, cs) || !nearGP(s.Variant.OccupiedSlotHours, vo) || !nearGP(s.Difference.SoldProfitGP, vs-cs) {
			t.Errorf("%s pooled %+v, want the blocks' summed totals", s.Role, s)
		}
		if co > 0 && vo > 0 && (s.Difference.RealizedGPPerSlotHour == nil || !nearGP(*s.Difference.RealizedGPPerSlotHour, vs/vo-cs/co)) {
			t.Errorf("%s rate difference %v, want %v from the summed totals", s.Role, s.Difference.RealizedGPPerSlotHour, vs/vo-cs/co)
		}
		want := fmt.Sprintf("%d blocks with counted decisions; a dependence-aware interval needs at least 8 paired blocks", len(blocks))
		if s.Sampling.Insufficient != want || s.Sampling.SoldProfitGP != nil || s.Sampling.Rate != nil {
			t.Errorf("%s sampling = %+v, want insufficient evidence and no interval", s.Role, s.Sampling)
		}
		if k := s.Concentration; k.Note == "" || (k.Without == nil) == (k.Unavailable == "") {
			t.Errorf("%s concentration = %+v, want the sensitivity or why it is unavailable", s.Role, k)
		}
		if s.Censoring == nil {
			t.Errorf("%s reports no censoring", s.Role)
		}
	}

	var pinned struct {
		Temporal struct {
			EmbargoSeconds int64 `json:"embargo_seconds"`
			Resample       struct {
				Iterations int     `json:"iterations"`
				Confidence float64 `json:"confidence"`
			} `json:"resample"`
		} `json:"temporal"`
		Control struct {
			FitBlocks []string `json:"fit_blocks"`
		} `json:"control"`
	}
	if err := json.Unmarshal(got.Manifest, &pinned); err != nil {
		t.Fatal(err)
	}
	if pinned.Temporal.EmbargoSeconds != 4*3600 || pinned.Temporal.Resample.Iterations == 0 || pinned.Temporal.Resample.Confidence == 0 ||
		!reflect.DeepEqual(pinned.Control.FitBlocks, []string{"train"}) {
		t.Errorf("pinned manifest = %s", got.Manifest)
	}
	pinnedPath := writePersonalContext(t, w, "temporal-pinned.json", string(got.Manifest))
	if again := w.MustRun(t, fw.BaseURL(), now, "backtest", "compare", "--manifest", pinnedPath, "--json").Stdout; again != first {
		t.Errorf("the pinned temporal manifest gave different output:\n%s\n%s", first, again)
	}

	text := w.MustRun(t, fw.BaseURL(), now, "backtest", "compare", "--manifest", path).Stdout
	for _, want := range []string{
		"Temporal blocks: state protocol reset (every block is replayed from the declared initial Personal context",
		"Embargo: 4h0m0s at the end of every block (label spans: control 4h0m0s = buy 1h0m0s + sell 1h0m0s + revisit lags 2h0m0s; joint-paths 4h0m0s",
		"Sampling: paired block bootstrap",
		"Temporal replay db-top-volume (sensitivity-control)",
		fmt.Sprintf("  Block train (train) %d..%d: 7 decisions, 3 embargoed   difference: sold profit ", shadowBase+30*3600, shadowBase+40*3600),
		"  Role development: 2 blocks (dev-1, dev-2)",
		"    sampling: insufficient evidence, no interval: 2 blocks with counted decisions; a dependence-aware interval needs at least 8 paired blocks",
		"  Role held-out: 1 blocks (held-out)",
		"    sampling: insufficient evidence, no interval: 1 blocks with counted decisions",
		"    concentration: ",
		"    censoring: control ",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text report lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "%") {
		t.Errorf("the text report prints a percentage:\n%s", text)
	}
}

// TestBacktestCompareTemporalRejections: an arm fitted on a held-out block,
// blocks out of role order, an embargo narrower than the widest label span
// and a block no longer than the embargo are each refused with no report.
func TestBacktestCompareTemporalRejections(t *testing.T) {
	t.Parallel()
	w, fw, now := compareWorkdir(t)
	cases := []struct {
		name, manifest, want string
	}{
		{"fit past the boundary", temporalManifestE2E("", "", `, "fit_blocks": ["held-out"]`),
			fmt.Sprintf(`the joint-paths arm fits on held-out block "held-out", whose labels lie past the validation boundary at %d; an arm may fit only on train blocks`, shadowBase+40*3600)},
		{"role order", temporalManifestE2E(strings.Join([]string{temporalE2EBlock("held-out", "held-out", 30),
			temporalE2EBlock("dev", "development", 40)}, ", "), "", ""),
			`temporal block "dev" (development) follows block "held-out" (held-out)`},
		{"narrow embargo", temporalManifestE2E("", `, "embargo_seconds": 7200`, ""),
			"embargo_seconds 7200 is narrower than the widest outcome-label span, 14400s for arm control (buy window 3600s + sell window 3600s + revisit lags 7200s)"},
		{"short block", temporalManifestE2E(temporalE2EBlock("train", "train", 30)+fmt.Sprintf(`, {"name": "dev", "role": "development", "start_ts": %d, "end_ts": %d}`,
			shadowBase+40*3600, shadowBase+44*3600), "", ""),
			`block "dev" spans 14400s, no longer than the 14400s embargo`},
	}
	for i, c := range cases {
		path := writePersonalContext(t, w, fmt.Sprintf("bad-temporal%d.json", i), c.manifest)
		res := w.Run(t, fw.BaseURL(), now, "backtest", "compare", "--manifest", path, "--json")
		if res.ExitCode != 1 || !strings.Contains(res.Stderr, c.want) || strings.TrimSpace(res.Stdout) != "" {
			t.Errorf("%s: exit %d, want 1 with %q and no report\nstdout:%s\nstderr:%s", c.name, res.ExitCode, c.want, res.Stdout, res.Stderr)
		}
	}
}
