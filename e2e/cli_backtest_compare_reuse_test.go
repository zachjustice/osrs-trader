package e2e

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// reuseOutcomes maps each unit a comparison reported to its reuse outcome
// ("hit", or "saved" once computed) and artifact file name.
func reuseOutcomes(t *testing.T, stderr string) (map[string]string, map[string]string, string) {
	t.Helper()
	outcome, artifact := map[string]string{}, map[string]string{}
	summary := ""
	for _, line := range strings.Split(stderr, "\n") {
		rest, ok := strings.CutPrefix(line, "reuse: ")
		if !ok {
			continue
		}
		action, unit, _ := strings.Cut(rest, " ")
		switch action {
		case "hit", "saved":
			i := strings.LastIndex(unit, " ")
			outcome[unit[:i]], artifact[unit[:i]] = action, unit[i+1:]
		case "miss":
		default:
			summary = line
		}
	}
	return outcome, artifact, summary
}

func sameExports(t *testing.T, want, got string) {
	t.Helper()
	n := 0
	if err := filepath.WalkDir(want, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(want, path)
		if err != nil {
			return err
		}
		a, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(filepath.Join(got, rel))
		if err != nil {
			return err
		}
		if string(a) != string(b) {
			t.Errorf("export %s differs from the clean run", rel)
		}
		n++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n < 4 {
		t.Fatalf("clean run exported only %d files", n)
	}
}

// TestBacktestCompareReusesSharedControl: two comparisons share a control
// and differ in their variant. With --reuse-dir the second replays only its
// variant, plus any concentration replay excluding an item the first did
// not select, and its report and exports match a run without the store.
// Deleting an artifact replays just that arm.
func TestBacktestCompareReusesSharedControl(t *testing.T) {
	t.Parallel()
	w, fw, now := compareWorkdir(t)
	blocks := []string{temporalE2EBlock("train", "train", 30)}
	for i := range 8 {
		blocks = append(blocks, temporalE2EBlock(fmt.Sprintf("dev-%d", i+1), "development", int64(40+10*i)))
	}
	blocks = append(blocks, temporalE2EBlock("held-out", "held-out", 120))
	raw := temporalManifestE2E(strings.Join(blocks, ","), "", "")
	raw = strings.Replace(raw, `"step_seconds": 3600`, `"step_seconds": 10800`, 1)
	raw = strings.Replace(raw, `"count": 40`, `"count": 34`, 1)
	raw = strings.Replace(raw, fmt.Sprint(temporalE2ECutoff), fmt.Sprint(shadowBase+132*3600+1), 1)
	raw = strings.Replace(raw, `"temporal":`, `"stress": {"items": [562]}, "temporal":`, 1)
	first := writePersonalContext(t, w, "first.json", raw)
	second := writePersonalContext(t, w, "second.json", strings.NewReplacer(`"seed": 546`, `"seed": 547`,
		`"name": "joint-paths"`, `"name": "relative-touch"`, `"experiment": "joint-paths"`, `"experiment": "relative-touch"`).Replace(raw))
	store := w.Path("reuse")
	args := func(manifest string, extra ...string) []string {
		return append([]string{"backtest", "compare", "--manifest", manifest, "--json"}, extra...)
	}

	clean := w.MustRun(t, fw.BaseURL(), now, args(second, "--export-dir", w.Path("clean"))...)
	if strings.Contains(clean.Stderr, "reuse:") {
		t.Fatalf("a run without --reuse-dir reported reuse: %s", clean.Stderr)
	}
	var cleanReport temporalJSONReport
	if err := json.Unmarshal([]byte(clean.Stdout), &cleanReport); err != nil {
		t.Fatal(err)
	}
	if s := cleanReport.Temporal.Replays[0].Summaries[0]; s.Sampling.SoldProfitGP == nil || s.Concentration.Without == nil {
		t.Fatal("fixture must exercise bootstrap and concentration replays")
	}

	cold := w.MustRun(t, fw.BaseURL(), now, args(first, "--export-dir", w.Path("first-export"), "--reuse-dir", store)...)
	coldOutcome, _, coldSummary := reuseOutcomes(t, cold.Stderr)
	t.Logf("cold first comparison: %s", coldSummary)
	for unit, outcome := range coldOutcome {
		if outcome != "saved" {
			t.Fatalf("empty store reused %s", unit)
		}
	}

	started := time.Now()
	warm := w.MustRun(t, fw.BaseURL(), now, args(second, "--export-dir", w.Path("warm"), "--reuse-dir", store)...)
	t.Logf("warm second comparison: %s wall; %s", time.Since(started).Round(time.Millisecond),
		func() string { _, _, s := reuseOutcomes(t, warm.Stderr); return s }())
	if warm.Stdout != clean.Stdout {
		t.Fatal("warm report differs from the clean run")
	}
	sameExports(t, w.Path("clean"), w.Path("warm"))

	outcome, artifact, summary := reuseOutcomes(t, warm.Stderr)
	hits, controlScenario := 0, ""
	for unit, got := range outcome {
		isControl := strings.Contains(unit, `" control`)
		switch {
		case isControl && !strings.Contains(unit, " exclusion "):
			if got != "hit" {
				t.Errorf("shared control unit %s was replayed", unit)
			}
			if strings.Contains(unit, `scenario "declared"`) {
				controlScenario = unit
			}
		case !isControl:
			if got != "saved" {
				t.Errorf("variant unit %s was reused from another comparison", unit)
			}
		}
		if got == "hit" {
			hits++
		}
	}
	if controlScenario == "" || !strings.Contains(summary, fmt.Sprintf("%d arm replays reused", hits)) ||
		!strings.Contains(summary, "elapsed") {
		t.Fatalf("missing reused control or summary %q:\n%s", summary, warm.Stderr)
	}

	// Each artifact records its inputs for inspection.
	record, err := os.ReadFile(filepath.Join(store, artifact[controlScenario]))
	if err != nil {
		t.Fatal(err)
	}
	var inspected struct {
		Data struct {
			Inputs struct {
				Replay  string `json:"replay"`
				Export  bool   `json:"export"`
				Profile struct {
					HorizonMinutes int `json:"horizon_minutes"`
				} `json:"profile"`
				Personal struct {
					Gold int64 `json:"gold"`
				} `json:"personal_context"`
			} `json:"inputs"`
		} `json:"data"`
	}
	if err := json.Unmarshal(record, &inspected); err != nil {
		t.Fatal(err)
	}
	if in := inspected.Data.Inputs; in.Replay != "db-top-volume" || !in.Export || in.Profile.HorizonMinutes != 120 || in.Personal.Gold != 8500000 {
		t.Fatalf("inspected inputs = %+v", in)
	}

	// Discarding one artifact replays only that arm.
	if err := os.Remove(filepath.Join(store, artifact[controlScenario])); err != nil {
		t.Fatal(err)
	}
	again := w.MustRun(t, fw.BaseURL(), now, args(second, "--export-dir", w.Path("again"), "--reuse-dir", store)...)
	if again.Stdout != clean.Stdout {
		t.Fatal("report after discarding an artifact differs")
	}
	sameExports(t, w.Path("clean"), w.Path("again"))
	againOutcome, _, _ := reuseOutcomes(t, again.Stderr)
	for unit, got := range againOutcome {
		want := "hit"
		if unit == controlScenario {
			want = "saved"
		}
		if got != want {
			t.Errorf("after discard, unit %s: %s, want %s", unit, got, want)
		}
	}

	bad := w.Run(t, fw.BaseURL(), now, args(second, "--export-dir", filepath.Join(store, "nested"), "--reuse-dir", store)...)
	if bad.ExitCode == 0 || !strings.Contains(bad.Stderr, "--reuse-dir and --export-dir must be separate directories") {
		t.Fatalf("overlapping reuse and export directories accepted: %+v", bad)
	}
}
