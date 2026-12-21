package e2e

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

func TestBacktestCompareCheckpointResume(t *testing.T) {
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
	manifest := writePersonalContext(t, w, "resume.json", raw)
	baselineDir, resumedDir, checkpoint := w.Path("baseline"), w.Path("resumed"), w.Path("checkpoint")
	args := []string{"backtest", "compare", "--manifest", manifest, "--json"}
	baseline := w.MustRun(t, fw.BaseURL(), now, append(args, "--export-dir", baselineDir)...)
	var report temporalJSONReport
	if err := json.Unmarshal([]byte(baseline.Stdout), &report); err != nil {
		t.Fatal(err)
	}
	dev := report.Temporal.Replays[0].Summaries[0]
	if dev.Sampling.SoldProfitGP == nil || dev.Concentration.Without == nil {
		t.Fatal("fixture must exercise bootstrap and concentration replay")
	}

	resumeArgs := append(args, "--export-dir", resumedDir, "--checkpoint-dir", checkpoint)
	saved := map[string]bool{}
	checkProgress := func(stderr string) {
		t.Helper()
		reused := map[string]bool{}
		for _, line := range strings.Split(stderr, "\n") {
			if unit, ok := strings.CutPrefix(line, "checkpoint: reused "); ok {
				reused[unit] = true
			}
			if unit, ok := strings.CutPrefix(line, "checkpoint: saved "); ok {
				if saved[unit] {
					t.Fatalf("completed unit replayed: %s", unit)
				}
				saved[unit] = true
				reused[unit] = true
			}
		}
		for unit := range saved {
			if !reused[unit] {
				t.Fatalf("no progress reported for completed unit %s", unit)
			}
		}
	}
	for i, marker := range []string{
		`checkpoint: saved db-top-volume scenario "gold-500k-slots-3" control`,
		`checkpoint: saved db-top-volume block "dev-1" control`,
		`checkpoint: saved db-top-volume exclusion "dev-1" control`,
	} {
		interrupted := w.InterruptAfter(t, fw.BaseURL(), now, marker, resumeArgs...)
		if interrupted.Stdout != "" {
			t.Fatalf("interruption produced a final report: %s", interrupted.Stdout)
		}
		if _, err := os.Stat(resumedDir); !os.IsNotExist(err) {
			t.Fatalf("interruption published exports: %v", err)
		}
		checkProgress(interrupted.Stderr)
		if i == 0 {
			if err := os.WriteFile(filepath.Join(checkpoint, ".partial-interrupted"), []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		} else if !strings.Contains(interrupted.Stderr, "ignoring incomplete temporary file") {
			t.Fatal("resume did not explain the incomplete record")
		}
	}
	resumed := w.MustRun(t, fw.BaseURL(), now, resumeArgs...)
	checkProgress(resumed.Stderr)
	if resumed.Stdout != baseline.Stdout {
		t.Fatal("resumed report differs from uninterrupted report")
	}
	if err := filepath.WalkDir(baselineDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(baselineDir, path)
		if err != nil {
			return err
		}
		want, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		got, err := os.ReadFile(filepath.Join(resumedDir, rel))
		if err != nil {
			return err
		}
		if string(got) != string(want) {
			t.Errorf("resumed export differs: %s", rel)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// The pinned manifest resolves to the same comparison. Re-export
	// through an existing empty directory symlink without replaying.
	pinned := writePersonalContext(t, w, "pinned-resume.json", string(report.Manifest))
	target, link := w.Path("new-export"), w.Path("export-link")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	again := w.MustRun(t, fw.BaseURL(), now, "backtest", "compare", "--manifest", pinned, "--json",
		"--export-dir", link, "--checkpoint-dir", checkpoint)
	checkProgress(again.Stderr)
	if again.Stdout != baseline.Stdout || strings.Contains(again.Stderr, "checkpoint: saved ") {
		t.Fatal("pinned replay did not reuse the completed comparison")
	}
	if _, err := os.Stat(filepath.Join(target, "comparison.json")); err != nil {
		t.Fatal(err)
	}
	overlapping := []string{filepath.Join(checkpoint, "nested")}
	if _, err := os.Stat(w.Path("CHECKPOINT")); err == nil {
		overlapping = append(overlapping, w.Path("CHECKPOINT", "nested"))
	}
	for _, dir := range overlapping {
		bad := w.Run(t, fw.BaseURL(), now, append(args, "--export-dir", dir, "--checkpoint-dir", checkpoint)...)
		if bad.ExitCode == 0 || !strings.Contains(bad.Stderr, "must be separate directories") {
			t.Fatalf("overlapping checkpoint and export accepted: %+v", bad)
		}
	}

	changed := writePersonalContext(t, w, "changed.json", strings.Replace(raw, `"seed": 546`, `"seed": 547`, 1))
	incompatible := w.Run(t, fw.BaseURL(), now, "backtest", "compare", "--manifest", changed,
		"--json", "--export-dir", w.Path("changed-export"), "--checkpoint-dir", checkpoint)
	if incompatible.ExitCode == 0 || incompatible.Stdout != "" || !strings.Contains(incompatible.Stderr, "checkpoint") ||
		strings.Contains(incompatible.Stderr, "checkpoint: reused") {
		t.Fatalf("incompatible checkpoint accepted: %+v", incompatible)
	}

	// A corrupt completed record must not be interpreted as a valid replay.
	records, err := filepath.Glob(filepath.Join(checkpoint, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range records {
		if filepath.Base(path) == "checkpoint.json" {
			continue
		}
		original, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		bad := w.Run(t, fw.BaseURL(), now, append(args, "--export-dir", w.Path("corrupt-export"), "--checkpoint-dir", checkpoint)...)
		if bad.ExitCode == 0 || bad.Stdout != "" || !strings.Contains(bad.Stderr, "corrupt or mismatched completed unit") {
			t.Fatalf("corrupt checkpoint accepted: %+v", bad)
		}
		if err := os.WriteFile(path, original, 0o600); err != nil {
			t.Fatal(err)
		}
		break
	}

	// Change a row within the pinned input span, keeping the original
	// manifest and binary. The input pin must prevent any reuse.
	price := int64(1234)
	w.SeedMarket(t, []harness.FiveMinuteRow{{TS: shadowBase, ItemID: shadowFire, AvgHighPrice: &price, AvgLowPrice: &price,
		HighPriceVolume: 300, LowPriceVolume: 300}})
	badInput := w.Run(t, fw.BaseURL(), now, append(args, "--export-dir", w.Path("bad-input-export"), "--checkpoint-dir", checkpoint)...)
	if badInput.ExitCode == 0 || badInput.Stdout != "" || !strings.Contains(badInput.Stderr, "input pins mismatch") ||
		strings.Contains(badInput.Stderr, "checkpoint: reused") {
		t.Fatalf("changed input checkpoint accepted: %+v", badInput)
	}

	// Restore the input row, then remove only rows strictly after the
	// non-bucket-aligned cutoff. The original digest still matches, but
	// replay is no longer possible due to the shortened collected span.
	w.SeedMarket(t, shadowMarket()[:1])
	db := harness.OpenMarketDB(t, w.DBPath())
	if _, err := db.Exec("DELETE FROM five_minute WHERE ts > ?", shadowBase+132*3600+1); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()
	shortened := w.Run(t, fw.BaseURL(), now, append(args, "--export-dir", w.Path("short-export"), "--checkpoint-dir", checkpoint)...)
	if shortened.ExitCode == 0 || shortened.Stdout != "" || !strings.Contains(shortened.Stderr, "no longer reaches accounting cutoff") ||
		strings.Contains(shortened.Stderr, "checkpoint: reused") {
		t.Fatalf("shortened input checkpoint accepted: %+v", shortened)
	}

	// Emptying the previously pinned market must also produce an explicit
	// checkpoint failure. The normal compare command retains its existing
	// insufficient-data report.
	db = harness.OpenMarketDB(t, w.DBPath())
	if _, err := db.Exec("DELETE FROM five_minute"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()
	empty := w.Run(t, fw.BaseURL(), now, append(args, "--export-dir", w.Path("empty-export"), "--checkpoint-dir", checkpoint)...)
	if empty.ExitCode == 0 || empty.Stdout != "" || !strings.Contains(empty.Stderr, "checkpoint: no collected data") ||
		strings.Contains(empty.Stderr, "checkpoint: reused") {
		t.Fatalf("empty input checkpoint accepted: %+v", empty)
	}
	ordinary := w.Run(t, fw.BaseURL(), now, args...)
	if ordinary.ExitCode != 0 || !strings.Contains(ordinary.Stdout, "No collected data") {
		t.Fatalf("normal insufficient-data report changed: %+v", ordinary)
	}
}
