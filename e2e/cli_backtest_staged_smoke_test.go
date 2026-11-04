package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// stagedArm is one stage of the staged ablation: an arm name, its
// experiment spec (empty is the shipped evaluator) and its top-N cut (zero
// is the manifest's).
type stagedArm struct {
	name, experiment string
	topN             int
}

// The staged ablation on the compare fixture. The production control and
// the revisit/timing stage are the same shipped evaluator, so their pair
// isolates the instrument: the controlled clock and manual revisits every
// arm shares. Each later stage is the registered experiment that adds its
// mechanism. Registered experiments do not compose, so the pairs form a tree
// of one-mechanism comparisons rooted at the revisit/timing baseline, not a
// cumulative chain: joint-paths and live-rerank each extend the baseline,
// and only feasible-alternatives builds on live-rerank's walk. Cumulative
// joint-paths+allocation stages need experiment composition, which is left
// as follow-up. The admission treatment cuts the control's universe to one
// item.
var (
	stagedControl  = stagedArm{name: "control"}
	stagedRevisit  = stagedArm{name: "revisit-timing"}
	stagedJoint    = stagedArm{name: "joint-paths", experiment: "joint-paths"}
	stagedRerank   = stagedArm{name: "live-rerank", experiment: "live-rerank"}
	stagedAlts     = stagedArm{name: "feasible-alternatives", experiment: "feasible-alternatives"}
	stagedAdmitted = stagedArm{name: "admission-top-1", topN: 1}
)

// stagedPairs are the one-mechanism stages, then the separate admission
// treatment against the control.
var stagedPairs = []struct {
	treatment        string
	control, variant stagedArm
}{
	{"experiment", stagedControl, stagedRevisit},
	{"experiment", stagedRevisit, stagedJoint},
	{"experiment", stagedRevisit, stagedRerank},
	{"experiment", stagedRerank, stagedAlts},
	{"admission", stagedControl, stagedAdmitted},
}

func (a stagedArm) json() string {
	s := fmt.Sprintf(`{"name": %q, "horizon_minutes": 120`, a.name)
	if a.experiment != "" {
		s += fmt.Sprintf(`, "experiment": %q`, a.experiment)
	}
	if a.topN > 0 {
		s += fmt.Sprintf(`, "top_n": %d`, a.topN)
	}
	return s + "}"
}

func stagedManifestJSON(treatment string, control, variant stagedArm) string {
	return fmt.Sprintf(`{
		"manifest_version": 1, "seed": 547, "treatment": %q,
		"replays": ["db-prefilter", "db-top-volume"], "top_n": 3,
		"clock": {"decisions": [%d, %d, %d], "cutoff_ts": %d},
		"execution": {"revisit": {"policy": "manual", "every_seconds": 1800}, "holding_mark": "bid", "replay_fill_rate": 0.1},
		"personal_context": {"gold": 8500000, "slots": 8},
		"control": %s,
		"variant": %s
	}`, treatment, compareDecisionsTS[0], compareDecisionsTS[1], compareDecisionsTS[2], compareCutoffTS, control.json(), variant.json())
}

// stagedArmFiles are what --export-dir writes for each arm on each replay.
var stagedArmFiles = []string{"result.json", "conservation.json", "decisions.json"}

// readExports reads every file an export directory holds, by relative path.
func readExports(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		out[rel], err = os.ReadFile(path)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestBacktestStagedSmoke is the staged-ablation smoke comparison: the
// production control and each staged variant, every one-mechanism pair and
// the admission treatment run through `flip backtest compare --export-dir`
// on the checked-in compare fixture, a fake Wiki and a disposable
// market.db. Every arm exports its manifest, conservation trace, decision
// export and result, and rerunning each pinned manifest reproduces every
// file byte for byte. It is a smoke test of the tooling: the synthetic
// sample supports no claim that any variant beats the control, so nothing
// here compares the arms' economics beyond the revisit/timing stage, which
// is the control's own evaluator.
func TestBacktestStagedSmoke(t *testing.T) {
	t.Parallel()
	w, fw, now := compareWorkdir(t)
	run := func(manifest, dir string) (map[string][]byte, string) {
		t.Helper()
		stdout := w.MustRun(t, fw.BaseURL(), now, "backtest", "compare", "--manifest", manifest, "--json", "--export-dir", dir).Stdout
		return readExports(t, dir), stdout
	}

	exports := make([]map[string][]byte, len(stagedPairs))
	traded := false
	for i, p := range stagedPairs {
		label := fmt.Sprintf("%s vs %s", p.control.name, p.variant.name)
		manifest := writePersonalContext(t, w, fmt.Sprintf("stage-%d.json", i), stagedManifestJSON(p.treatment, p.control, p.variant))
		files, stdout := run(manifest, w.Path(fmt.Sprintf("stage-%d", i)))
		exports[i] = files

		var report compareJSONReport
		if err := json.Unmarshal([]byte(stdout), &report); err != nil {
			t.Fatalf("%s: compare --json: %v\n%s", label, err, stdout)
		}
		var exported, printed any
		if err := json.Unmarshal(files["comparison.json"], &exported); err != nil {
			t.Fatalf("%s: comparison.json: %v", label, err)
		}
		_ = json.Unmarshal([]byte(stdout), &printed)
		if !reflect.DeepEqual(exported, printed) {
			t.Errorf("%s: comparison.json is not the printed comparison", label)
		}
		if !bytes.Equal(bytes.TrimSpace(files["manifest.json"]), bytes.TrimSpace(mustIndent(t, report.Manifest))) {
			t.Errorf("%s: manifest.json is not the comparison's pinned manifest", label)
		}
		var pinned compareJSONManifest
		if err := json.Unmarshal(files["manifest.json"], &pinned); err != nil || pinned.Seed != 547 || len(pinned.Pins.Admission) != 4 ||
			pinned.Pins.Input.SHA256 == "" || pinned.Clock.SHA256 == "" {
			t.Errorf("%s: manifest.json lacks its pins (%v):\n%s", label, err, files["manifest.json"])
		}

		for _, rc := range report.Replays {
			sc := rc.Scenarios[0]
			for role, arm := range map[string]compareJSONArm{"control": sc.Control, "variant": sc.Variant} {
				where := fmt.Sprintf("%s: %s %s", label, rc.Replay, role)
				var result struct {
					Economics      backtestJSONEconomics `json:"economics"`
					UniverseSHA256 string                `json:"universe_sha256"`
					Conservation   json.RawMessage       `json:"conservation"`
					Decisions      json.RawMessage       `json:"decisions"`
				}
				var conservation []struct {
					TS   int64  `json:"ts"`
					Kind string `json:"kind"`
				}
				var decisions []struct {
					TS int64 `json:"ts"`
				}
				dir := filepath.Join(rc.Replay, role)
				for name, v := range map[string]any{"result.json": &result, "conservation.json": &conservation, "decisions.json": &decisions} {
					if err := json.Unmarshal(files[filepath.Join(dir, name)], v); err != nil {
						t.Fatalf("%s %s: %v", where, name, err)
					}
				}
				if result.UniverseSHA256 != arm.AdmissionSHA256 || !nearGP(result.Economics.SoldProfitGP, arm.Economics.SoldProfitGP) ||
					!nearGP(result.Economics.OccupiedSlotHours, arm.Economics.OccupiedSlotHours) {
					t.Errorf("%s result.json is not the arm the comparison paired", where)
				}
				if result.Conservation != nil || result.Decisions != nil {
					t.Errorf("%s result.json repeats the conservation trace or decision export", where)
				}
				if len(decisions) != len(compareDecisionsTS) || len(conservation) != len(compareDecisionsTS)+1 ||
					conservation[len(conservation)-1].Kind != "boundary" {
					t.Errorf("%s exported %d decisions and %d conservation points, want one per decision and the boundary",
						where, len(decisions), len(conservation))
				}
				for j, d := range decisions {
					if d.TS != compareDecisionsTS[j] || conservation[j].TS != compareDecisionsTS[j] {
						t.Errorf("%s export %d is at %d / %d, want decision %d", where, j, d.TS, conservation[j].TS, compareDecisionsTS[j])
					}
				}
				traded = traded || arm.Economics.OccupiedSlotHours > 0
			}
		}
		if p.variant == stagedRevisit {
			for _, rc := range report.Replays {
				if d := rc.Scenarios[0].Difference; d.SoldProfitGP != 0 || d.OccupiedSlotHours != 0 || d.CapitalGPHours != 0 {
					t.Errorf("%s: %s the control's own evaluator differs from the control by %+v", label, rc.Replay, d)
				}
			}
		}
	}
	if !traded {
		t.Fatal("no arm occupied a Slot, so the smoke comparison exercises nothing")
	}

	// A pair whose control is an earlier pair's variant shares that arm, so
	// its control exports equal that variant's, byte for byte.
	for _, link := range []struct{ earlier, later int }{{0, 1}, {0, 2}, {2, 3}} {
		for _, replay := range []string{"db-prefilter", "db-top-volume"} {
			for _, name := range stagedArmFiles {
				v, c := filepath.Join(replay, "variant", name), filepath.Join(replay, "control", name)
				if !bytes.Equal(exports[link.earlier][v], exports[link.later][c]) {
					t.Errorf("stage %s's %s differs from stage %s's %s", stagedPairs[link.earlier].variant.name, v, stagedPairs[link.later].control.name, c)
				}
			}
		}
	}

	// Each pinned manifest reruns to the same files.
	for i, p := range stagedPairs {
		pinned := w.Path(fmt.Sprintf("stage-%d", i), "manifest.json")
		again, _ := run(pinned, w.Path(fmt.Sprintf("stage-%d-again", i)))
		if len(again) != len(exports[i]) || len(again) != 2+2*2*len(stagedArmFiles) {
			t.Errorf("%s vs %s: exported %d files, then %d", p.control.name, p.variant.name, len(exports[i]), len(again))
		}
		for name, b := range exports[i] {
			if !bytes.Equal(again[name], b) {
				t.Errorf("%s vs %s: rerunning the pinned manifest changed %s", p.control.name, p.variant.name, name)
			}
		}
	}
}

func mustIndent(t *testing.T, raw json.RawMessage) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := json.Indent(&b, raw, "", "  "); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestBacktestCompareExportDirRefusesAFile: an export directory that cannot
// be created fails the command rather than reporting without its evidence.
func TestBacktestCompareExportDirRefusesAFile(t *testing.T) {
	t.Parallel()
	w, fw, now := compareWorkdir(t)
	manifest := writePersonalContext(t, w, "manifest.json", stagedManifestJSON("experiment", stagedControl, stagedJoint))
	blocker := writePersonalContext(t, w, "not-a-dir", "")
	res := w.Run(t, fw.BaseURL(), now, "backtest", "compare", "--manifest", manifest, "--export-dir", blocker)
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, "--export-dir:") {
		t.Errorf("exit %d stderr %s, want a refused export directory", res.ExitCode, res.Stderr)
	}
}

// TestBacktestCompareExportDirRefusesAReusedDirectory: an export directory
// that already holds a comparison's files fails the command rather than
// leaving stale evidence next to the new manifest.
func TestBacktestCompareExportDirRefusesAReusedDirectory(t *testing.T) {
	t.Parallel()
	w, fw, now := compareWorkdir(t)
	manifest := writePersonalContext(t, w, "manifest.json", stagedManifestJSON("experiment", stagedControl, stagedJoint))
	dir := w.Path("export")
	w.MustRun(t, fw.BaseURL(), now, "backtest", "compare", "--manifest", manifest, "--export-dir", dir)
	res := w.Run(t, fw.BaseURL(), now, "backtest", "compare", "--manifest", manifest, "--export-dir", dir)
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, "--export-dir:") || !strings.Contains(res.Stderr, "not empty") {
		t.Errorf("exit %d stderr %s, want a refused non-empty export directory", res.ExitCode, res.Stderr)
	}
}
