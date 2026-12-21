package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestComparisonBenchmark runs the documented command once with one cold,
// one warm and one profile run, then checks the record names the machine,
// build and settings, the fixed workload reaches every path the benchmark
// times, and diff catches a changed result in each compared area while
// keeping the build's code version as provenance. It asserts no timing.
func TestComparisonBenchmark(t *testing.T) {
	cpu, heap := filepath.Join(t.TempDir(), "cpu"), filepath.Join(t.TempDir(), "heap")
	t.Setenv("FLIP_CPUPROFILE", cpu)
	t.Setenv("FLIP_MEMPROFILE", heap)
	out := filepath.Join(t.TempDir(), "base")
	var stdout, stderr bytes.Buffer
	if code := cli(context.Background(), []string{"-out", out, "-cold", "1", "-warm", "1"}, &stdout, &stderr); code != 0 {
		t.Fatalf("comparebench exited %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	for _, path := range []string{cpu, heap} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("inherited profile %s: want no file, stat returned %v", path, err)
		}
	}
	t.Run("relative binary", func(t *testing.T) {
		if err := os.MkdirAll(filepath.Join(out, "cmd", "flip"), 0755); err != nil {
			t.Fatal(err)
		}
		t.Chdir(out)
		bin := "./flip"
		var buf bytes.Buffer
		if code := cli(context.Background(), []string{"-bin", bin, "-out", t.TempDir(), "-cold", "1", "-warm", "0", "-profile=false"}, &buf, &buf); code != 0 {
			t.Fatalf("relative binary: %s", buf.String())
		}
	})
	var rec Record
	readJSON(t, filepath.Join(out, "bench.json"), &rec)

	t.Run("record", func(t *testing.T) {
		b := rec.Build
		if rec.Workload != workloadVersion || rec.Machine.OS == "" || rec.Machine.LogicalCPUs == 0 {
			t.Errorf("workload %q on machine %+v", rec.Workload, rec.Machine)
		}
		if len(b.SHA256) != 64 || b.GoVersion == "" || !b.hasTag("pprof") || b.Source == "" || rec.CodeVersion == "" {
			t.Errorf("build %+v with code version %q, want the binary's digest, Go version, pprof tag, source and code version", b, rec.CodeVersion)
		}
		if s := rec.Settings; s.Cold != 1 || s.Warm != 1 || !s.Profile || len(s.Command) == 0 {
			t.Errorf("settings %+v", s)
		}
		var phases []string
		for _, r := range rec.Runs {
			phases = append(phases, r.Phase)
			if r.WallSeconds <= 0 || r.UserSeconds+r.SysSeconds <= 0 || r.MaxRSSBytes <= 0 {
				t.Errorf("%s run measured %+v", r.Phase, r)
			}
			if a := r.Allocations; a == nil || a.TotalAllocBytes == 0 || a.Mallocs == 0 || a.NumGC == 0 {
				t.Errorf("%s run allocations %+v", r.Phase, a)
			}
		}
		if strings.Join(phases, ",") != "cold,warm,profile" {
			t.Errorf("phases %v, want cold,warm,profile", phases)
		}
		if _, ok := rec.Summary["profile"]; ok || rec.Summary["cold"].Runs != 1 || rec.Summary["warm"].Runs != 1 {
			t.Errorf("summary %+v, want cold and warm apart and the profile run in neither", rec.Summary)
		}
		for _, name := range []string{"cpu.pprof", "heap.pprof"} {
			if info, err := os.Stat(filepath.Join(out, "profile", name)); err != nil || info.Size() == 0 {
				t.Errorf("profile %s: %v", name, err)
			}
		}
		if !strings.Contains(stdout.String(), "go tool pprof -top") {
			t.Errorf("stdout names no profile command:\n%s", stdout.String())
		}
	})

	t.Run("workload reaches every path", func(t *testing.T) {
		export := filepath.Join(out, "export")
		var c struct {
			Manifest struct {
				Pins struct {
					Admission []struct {
						Replay, Arm, SHA256 string
					} `json:"admission"`
				} `json:"pins"`
			} `json:"manifest"`
			Replays []struct {
				Replay    string `json:"replay"`
				Scenarios []struct {
					Name     string `json:"name"`
					Stress   bool   `json:"stress"`
					Personal struct {
						Gold int64 `json:"gold"`
					} `json:"personal_context"`
					Control struct {
						AdmissionSHA256 string `json:"admission_sha256"`
						Economics       struct {
							SoldProfitGP float64 `json:"sold_profit_gp"`
						} `json:"economics"`
					} `json:"control"`
				} `json:"scenarios"`
			} `json:"replays"`
			Temporal *struct {
				StateProtocol string `json:"state_protocol"`
				Replays       []struct {
					Replay string `json:"replay"`
					Blocks []struct {
						Name      string          `json:"name"`
						Decisions []int64         `json:"decisions"`
						Control   json.RawMessage `json:"control"`
					} `json:"blocks"`
					Summaries []struct {
						Role     string `json:"role"`
						Sampling struct {
							SoldProfitGP *struct{ Lower, Upper float64 } `json:"sold_profit_gp"`
						} `json:"sampling"`
						Concentration struct {
							Without json.RawMessage `json:"without"`
						} `json:"concentration"`
					} `json:"summaries"`
				} `json:"replays"`
			} `json:"temporal"`
		}
		readJSON(t, filepath.Join(export, "comparison.json"), &c)
		if len(c.Replays) != 2 || c.Replays[0].Replay != "db-prefilter" || c.Replays[1].Replay != "db-top-volume" {
			t.Fatalf("replays %+v, want both DB replays", c.Replays)
		}
		for _, rc := range c.Replays {
			stress, profits := 0, map[float64]bool{}
			for _, s := range rc.Scenarios {
				if s.Stress {
					stress++
				}
				profits[s.Control.Economics.SoldProfitGP] = true
			}
			if stress < 2 || len(profits) < 2 {
				t.Errorf("%s: %d stress scenarios with %d distinct control profits, want several resource scenarios that change the result", rc.Replay, stress, len(profits))
			}
		}
		if a, b := c.Replays[0].Scenarios[0].Control.AdmissionSHA256, c.Replays[1].Scenarios[0].Control.AdmissionSHA256; a == b {
			t.Errorf("both replays admitted %s, so the top-N cut truncates nothing", a)
		}
		if len(c.Manifest.Pins.Admission) != 4 {
			t.Errorf("admission pins %+v, want one per replay and arm", c.Manifest.Pins.Admission)
		}
		tc := c.Temporal
		if tc == nil || tc.StateProtocol != "reset" || len(tc.Replays) != 2 {
			t.Fatalf("temporal %+v, want reset blocks on both replays", tc)
		}
		for _, tr := range tc.Replays {
			for _, b := range tr.Blocks {
				if len(b.Decisions) == 0 || len(b.Control) == 0 {
					t.Errorf("%s block %s was not replayed", tr.Replay, b.Name)
				}
			}
			intervals, reruns := 0, 0
			for _, s := range tr.Summaries {
				if s.Sampling.SoldProfitGP != nil {
					intervals++
				}
				if len(s.Concentration.Without) > 0 && string(s.Concentration.Without) != "null" {
					reruns++
				}
			}
			if intervals == 0 || reruns != len(tr.Summaries) {
				t.Errorf("%s: %d roles with an interval and %d concentration reruns of %d roles", tr.Replay, intervals, reruns, len(tr.Summaries))
			}
		}
		for _, replay := range []string{"db-prefilter", "db-top-volume"} {
			for _, arm := range []string{"control", "variant"} {
				dir := filepath.Join(export, replay, arm)
				var decisions, conservation []json.RawMessage
				readJSON(t, filepath.Join(dir, "decisions.json"), &decisions)
				readJSON(t, filepath.Join(dir, "conservation.json"), &conservation)
				var result struct {
					UniverseSHA256 string `json:"universe_sha256"`
				}
				readJSON(t, filepath.Join(dir, "result.json"), &result)
				if len(decisions) != len(benchBlocks) || len(conservation) == 0 || result.UniverseSHA256 == "" {
					t.Errorf("%s/%s exported %d decisions, %d conservation rows and universe %q", replay, arm,
						len(decisions), len(conservation), result.UniverseSHA256)
				}
			}
		}
	})

	t.Run("diff", func(t *testing.T) {
		copyOf := func(t *testing.T) string {
			dir := filepath.Join(t.TempDir(), "candidate")
			if err := copyTree(out, dir); err != nil {
				t.Fatal(err)
			}
			return dir
		}
		var buf bytes.Buffer
		if code := cli(context.Background(), []string{"diff", out, copyOf(t)}, &buf, &buf); code != 0 || !strings.Contains(buf.String(), "results identical") {
			t.Fatalf("diff of a copy exited %d:\n%s", code, buf.String())
		}

		rebuilt := copyOf(t)
		for _, f := range []struct{ file, path string }{{"manifest.json", "pins.code_version"}, {"comparison.json", "manifest.pins.code_version"}} {
			editJSON(t, filepath.Join(rebuilt, "export", f.file), f.path, func(any) any { return "0123456789abcdef+modified" })
		}
		buf.Reset()
		if code := cli(context.Background(), []string{"diff", out, rebuilt}, &buf, &buf); code != 0 ||
			!strings.Contains(buf.String(), "code version 0123456789abcdef+modified") || !strings.Contains(buf.String(), "code version "+rec.CodeVersion) {
			t.Errorf("another build's identical result: exit %d, want 0 with both code versions shown:\n%s", code, buf.String())
		}

		bump := func(v any) any {
			f, err := strconv.ParseFloat(string(v.(json.Number)), 64)
			if err != nil {
				t.Fatal(err)
			}
			return json.Number(strconv.FormatFloat(f+1, 'g', -1, 64))
		}
		for _, c := range []struct {
			area, file, path string
			edit             func(any) any
		}{
			{areaDecisions, "db-prefilter/variant/decisions.json", "[0].items[0].rank", bump},
			{areaConserve, "db-top-volume/control/conservation.json", "[0].spendable_gp", bump},
			{areaIntervals, "comparison.json", "temporal.replays[0].summaries[0].sampling.sold_profit_gp.lower", bump},
			{areaAdmission, "comparison.json", "replays[1].scenarios[0].variant.admission_sha256", func(any) any { return strings.Repeat("0", 64) }},
		} {
			t.Run(c.area, func(t *testing.T) {
				dir := copyOf(t)
				editJSON(t, filepath.Join(dir, "export", c.file), c.path, c.edit)
				var buf bytes.Buffer
				code := cli(context.Background(), []string{"diff", out, dir}, &buf, &buf)
				want := fmt.Sprintf("%s: 1\n  %s %s: ", c.area, c.file, c.path)
				if code != 1 || !strings.Contains(buf.String(), "results differ: 1 differences") || !strings.Contains(buf.String(), want) {
					t.Errorf("exit %d, want 1 reporting %q:\n%s", code, want, buf.String())
				}
			})
		}
	})
}

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

// editJSON replaces the value at path, in diff's path notation, in the
// JSON file at file.
func editJSON(t *testing.T, file, path string, edit func(any) any) {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		t.Fatal(err)
	}
	var steps []any
	for _, part := range strings.Split(strings.ReplaceAll(path, "[", ".["), ".") {
		switch {
		case part == "":
		case strings.HasPrefix(part, "["):
			i, err := strconv.Atoi(strings.Trim(part, "[]"))
			if err != nil {
				t.Fatalf("path %s: %v", path, err)
			}
			steps = append(steps, i)
		default:
			steps = append(steps, part)
		}
	}
	var set func(node any, steps []any) any
	set = func(node any, steps []any) any {
		if len(steps) == 0 {
			return edit(node)
		}
		switch k := steps[0].(type) {
		case int:
			list, ok := node.([]any)
			if !ok || k >= len(list) {
				t.Fatalf("%s: no element %d on path %s", file, k, path)
			}
			list[k] = set(list[k], steps[1:])
		case string:
			obj, ok := node.(map[string]any)
			if _, has := obj[k]; !ok || !has {
				t.Fatalf("%s: no key %q on path %s", file, k, path)
			}
			obj[k] = set(obj[k], steps[1:])
		}
		return node
	}
	doc = set(doc, steps)
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestExactExportDiff(t *testing.T) {
	base, candidate := t.TempDir(), t.TempDir()
	write := func(dir, data string) {
		if err := os.WriteFile(filepath.Join(dir, "conservation.json"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(base, "[9007199254740992]")
	for data, want := range map[string]int{"[9007199254740993]": 1, "[9007199254740992.0]": 0, "[9007199254740992] {}": 1} {
		write(candidate, data)
		var buf bytes.Buffer
		if got := cli(context.Background(), []string{"diff", base, candidate}, &buf, &buf); got != want {
			t.Errorf("%s exit %d, want %d: %s", data, got, want, buf.String())
		}
	}
}
