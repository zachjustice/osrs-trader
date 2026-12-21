package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// hookFile is the -tags pprof hook that writes allocation totals and
// profiles (cmd/flip/pprof_profile.go).
const hookFile = "cmd/flip/pprof_profile.go"

type options struct {
	// Repo is the checkout to build; Root is this one, which supplies the
	// hook. Bin, when set, is measured instead of a build.
	Repo, Root, Bin string
	Out             string
	Cold, Warm      int
	Profile         bool
}

// Record is bench.json: what ran, where, and what each run cost.
type Record struct {
	Workload string    `json:"workload"`
	Started  time.Time `json:"started"`
	Machine  Machine   `json:"machine"`
	Build    Build     `json:"build"`
	Settings Settings  `json:"settings"`
	// CodeVersion is the pinned manifest's, as the comparison saw it.
	CodeVersion string `json:"code_version"`
	Runs        []Run  `json:"runs"`
	// Summary is per phase, profile runs excluded.
	Summary map[string]Summary `json:"summary"`
}

// Settings are the run settings a timing depends on.
type Settings struct {
	Cold    int      `json:"cold"`
	Warm    int      `json:"warm"`
	Profile bool     `json:"profile"`
	Command []string `json:"command"`
	// Env is the Go runtime environment the runs inherited; empty is the
	// runtime's default.
	Env map[string]string `json:"env"`
}

// Run is one flip process. Phase is cold, warm, prime or profile.
type Run struct {
	Phase       string    `json:"phase"`
	WallSeconds float64   `json:"wall_seconds"`
	UserSeconds float64   `json:"user_seconds"`
	SysSeconds  float64   `json:"sys_seconds"`
	MaxRSSBytes int64     `json:"max_rss_bytes"`
	Allocations *MemStats `json:"allocations,omitempty"`
	Profiles    []string  `json:"profiles,omitempty"`
}

// MemStats is what the hook reports from runtime.MemStats at exit.
type MemStats struct {
	TotalAllocBytes uint64 `json:"total_alloc_bytes"`
	Mallocs         uint64 `json:"mallocs"`
	Frees           uint64 `json:"frees"`
	HeapSysBytes    uint64 `json:"heap_sys_bytes"`
	SysBytes        uint64 `json:"sys_bytes"`
	NumGC           uint64 `json:"num_gc"`
	PauseTotalNs    uint64 `json:"pause_total_ns"`
}

// Summary is the minimum, median and maximum of a phase's runs.
type Summary struct {
	Runs            int         `json:"runs"`
	WallSeconds     [3]float64  `json:"wall_seconds"`
	CPUSeconds      [3]float64  `json:"cpu_seconds"`
	MaxRSSBytes     [3]float64  `json:"max_rss_bytes"`
	TotalAllocBytes *[3]float64 `json:"total_alloc_bytes,omitempty"`
	Mallocs         *[3]float64 `json:"mallocs,omitempty"`
}

var compareArgs = []string{"backtest", "compare", "--manifest", "manifest.json", "--json", "--export-dir"}

// bench builds or reads the binary, writes the workload and runs it: cold
// runs each in a fresh copy of the workload, warm runs reusing the last cold
// run's directory, and a profile run apart from both. Every run's export
// must equal the first's. It leaves bench.json, the first cold run's export
// and any profiles in Out.
func bench(ctx context.Context, o options, log io.Writer) (*Record, error) {
	if o.Cold < 1 {
		return nil, errors.New("-cold must be at least 1: warm runs reuse a cold run's directory and the export comes from the first")
	}
	if err := requireEmpty(o.Out); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(o.Out, 0o755); err != nil {
		return nil, err
	}
	out, err := filepath.Abs(o.Out)
	if err != nil {
		return nil, err
	}
	rec := &Record{Workload: workloadVersion, Started: time.Now().UTC(), Machine: readMachine(),
		Settings: Settings{Cold: o.Cold, Warm: o.Warm, Profile: o.Profile,
			Command: append(append([]string{"flip"}, compareArgs...), "DIR"), Env: map[string]string{}}}
	for _, k := range []string{"GOMAXPROCS", "GOGC", "GOMEMLIMIT", "GODEBUG"} {
		rec.Settings.Env[k] = os.Getenv(k)
	}

	bin := o.Bin
	if bin == "" {
		bin = filepath.Join(out, "flip")
		fmt.Fprintf(log, "building %s with -tags pprof\n", o.Repo)
		if rec.Build.Overlay, err = build(ctx, o.Repo, o.Root, bin); err != nil {
			return nil, err
		}
	}
	bin, err = filepath.Abs(bin)
	if err != nil {
		return nil, err
	}
	overlay := rec.Build.Overlay
	if rec.Build, err = readBuild(bin); err != nil {
		return nil, fmt.Errorf("read build of %s: %w", bin, err)
	}
	rec.Build.Overlay = overlay
	if o.Bin == "" {
		rec.Build.Source = o.Repo
		rec.Build.SourceRevision, rec.Build.SourceModified = gitState(o.Repo)
	}
	hooked := rec.Build.hasTag("pprof")
	if o.Profile && !hooked {
		return nil, fmt.Errorf("%s was not built with -tags pprof, so it cannot write profiles; omit -bin or pass -profile=false", bin)
	}
	fmt.Fprintf(log, "build: %s\n", rec.Build.Label())

	fixture := filepath.Join(out, "fixture")
	if err := writeFixture(fixture); err != nil {
		return nil, fmt.Errorf("write workload: %w", err)
	}
	mapping := benchMapping()
	wiki := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mapping" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(mapping)
	}))
	defer wiki.Close()

	scratch, err := os.MkdirTemp("", "comparebench-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(scratch)
	reference := filepath.Join(out, "export")
	fresh := func(name string) (string, error) {
		dir := filepath.Join(scratch, name)
		return dir, copyTree(fixture, dir)
	}
	invoke := func(phase, workdir, export string, profiles []string) error {
		r, codeVersion, err := runOnce(ctx, bin, workdir, export, wiki.URL, hooked, profiles)
		if err != nil {
			return fmt.Errorf("%s run %d: %w", phase, len(rec.Runs)+1, err)
		}
		r.Phase = phase
		if export != reference {
			diffs, err := diffExports(reference, export, 0)
			if err != nil {
				return err
			}
			if len(diffs) > 0 {
				return fmt.Errorf("%s run %d exported a different result from the first run (%d differences, first %s); the comparison is not deterministic",
					phase, len(rec.Runs)+1, len(diffs), diffs[0])
			}
		}
		rec.CodeVersion = codeVersion
		rec.Runs = append(rec.Runs, r)
		fmt.Fprintf(log, "%-7s wall %6.2fs  cpu %6.2fs  max RSS %s%s\n", phase, r.WallSeconds, r.UserSeconds+r.SysSeconds,
			mib(float64(r.MaxRSSBytes)), allocLabel(r.Allocations))
		return nil
	}

	var last string
	for i := range o.Cold {
		dir, err := fresh(fmt.Sprintf("cold-%d", i))
		if err != nil {
			return nil, err
		}
		export := reference
		if i > 0 {
			export = filepath.Join(scratch, fmt.Sprintf("cold-%d-export", i))
		}
		if err := invoke("cold", dir, export, nil); err != nil {
			return nil, err
		}
		last = dir
	}
	for i := range o.Warm {
		if err := invoke("warm", last, filepath.Join(scratch, fmt.Sprintf("warm-%d-export", i)), nil); err != nil {
			return nil, err
		}
	}
	if o.Profile {
		dir, err := fresh("profile")
		if err != nil {
			return nil, err
		}
		profiles := []string{filepath.Join(out, "profile", "cpu.pprof"), filepath.Join(out, "profile", "heap.pprof")}
		if err := os.MkdirAll(filepath.Dir(profiles[0]), 0o755); err != nil {
			return nil, err
		}
		if err := invoke("profile", dir, filepath.Join(scratch, "profile-export"), profiles); err != nil {
			return nil, err
		}
	}

	rec.Summary = map[string]Summary{}
	for _, phase := range []string{"cold", "warm"} {
		var runs []Run
		for _, r := range rec.Runs {
			if r.Phase == phase {
				runs = append(runs, r)
			}
		}
		if len(runs) > 0 {
			rec.Summary[phase] = summarize(runs)
		}
	}
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(out, "bench.json"), append(b, '\n'), 0o644); err != nil {
		return nil, err
	}
	return rec, nil
}

// build compiles repo's cmd/flip with -tags pprof. A checkout other than
// root gets root's hook overlaid, so every revision is measured through the
// same hook; it returns the overlaid file, or "" when there was none.
func build(ctx context.Context, repo, root, bin string) (string, error) {
	args := []string{"build", "-tags", "pprof", "-o", bin}
	overlay := ""
	same, err := sameDir(repo, root)
	if err != nil {
		return "", err
	}
	if !same {
		hook, err := filepath.Abs(filepath.Join(root, hookFile))
		if err != nil {
			return "", err
		}
		target, err := filepath.Abs(filepath.Join(repo, hookFile))
		if err != nil {
			return "", err
		}
		spec, _ := json.Marshal(map[string]map[string]string{"Replace": {target: hook}})
		path := bin + ".overlay.json"
		if err := os.WriteFile(path, spec, 0o644); err != nil {
			return "", err
		}
		defer os.Remove(path)
		args = append(args, "-overlay", path)
		overlay = hookFile
	}
	cmd := exec.CommandContext(ctx, "go", append(args, "./cmd/flip")...)
	cmd.Dir = repo
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("go build in %s: %v\n%s", repo, err, stderr.String())
	}
	return overlay, nil
}

func sameDir(a, b string) (bool, error) {
	ai, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	bi, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	return os.SameFile(ai, bi), nil
}

// runOnce runs the comparison in workdir, exporting to export, and returns
// its cost and the code version its pinned manifest records. profiles, when
// set, are the CPU and heap profile paths.
func runOnce(ctx context.Context, bin, workdir, export, wikiURL string, hooked bool, profiles []string) (Run, string, error) {
	var r Run
	stats := filepath.Join(workdir, "memstats.json")
	_ = os.Remove(stats)
	cmd := exec.CommandContext(ctx, bin, append(slices.Clone(compareArgs), export)...)
	cmd.Dir = workdir
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return key == "FLIP_CPUPROFILE" || key == "FLIP_MEMPROFILE" || key == "FLIP_MEMSTATS"
	})
	cmd.Env = append(env, "FLIP_API_BASE="+wikiURL, "FLIP_NOW="+strconv.FormatInt(benchNow, 10),
		"HOME="+workdir, "NO_COLOR=1", "TERM=dumb")
	if hooked {
		cmd.Env = append(cmd.Env, "FLIP_MEMSTATS="+stats)
	}
	if len(profiles) == 2 {
		cmd.Env = append(cmd.Env, "FLIP_CPUPROFILE="+profiles[0], "FLIP_MEMPROFILE="+profiles[1])
		r.Profiles = profiles
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	start := time.Now()
	err := cmd.Run()
	r.WallSeconds = time.Since(start).Seconds()
	if err != nil {
		return r, "", fmt.Errorf("flip %v: %v\n%s", cmd.Args[1:], err, stderr.String())
	}
	r.UserSeconds = cmd.ProcessState.UserTime().Seconds()
	r.SysSeconds = cmd.ProcessState.SystemTime().Seconds()
	if ru, ok := cmd.ProcessState.SysUsage().(*syscall.Rusage); ok {
		r.MaxRSSBytes = maxRSSBytes(ru)
	}
	// An InsufficientDataError prints its reason and exits 0 without an
	// export, so a missing comparison.json is a failed run.
	var report struct {
		Version  int `json:"comparison_version"`
		Manifest struct {
			Pins struct {
				CodeVersion string `json:"code_version"`
			} `json:"pins"`
		} `json:"manifest"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil || report.Version == 0 {
		return r, "", fmt.Errorf("flip printed no comparison: %s", firstLine(stdout.String()))
	}
	if _, err := os.Stat(filepath.Join(export, "comparison.json")); err != nil {
		return r, "", fmt.Errorf("flip wrote no export: %v", err)
	}
	if hooked {
		raw, err := os.ReadFile(stats)
		if err != nil {
			return r, "", fmt.Errorf("the pprof build wrote no allocation totals: %v", err)
		}
		r.Allocations = &MemStats{}
		if err := json.Unmarshal(raw, r.Allocations); err != nil {
			return r, "", fmt.Errorf("allocation totals: %v", err)
		}
	}
	return r, report.Manifest.Pins.CodeVersion, nil
}

// maxRSSBytes reads ru_maxrss, which Linux reports in KiB and macOS in bytes.
func maxRSSBytes(ru *syscall.Rusage) int64 {
	if runtime.GOOS == "darwin" {
		return int64(ru.Maxrss)
	}
	return int64(ru.Maxrss) * 1024
}

func summarize(runs []Run) Summary {
	spread := func(f func(Run) float64) [3]float64 {
		v := make([]float64, len(runs))
		for i, r := range runs {
			v[i] = f(r)
		}
		slices.Sort(v)
		median := v[len(v)/2]
		if len(v)%2 == 0 {
			median = (v[len(v)/2-1] + v[len(v)/2]) / 2
		}
		return [3]float64{v[0], median, v[len(v)-1]}
	}
	s := Summary{Runs: len(runs),
		WallSeconds: spread(func(r Run) float64 { return r.WallSeconds }),
		CPUSeconds:  spread(func(r Run) float64 { return r.UserSeconds + r.SysSeconds }),
		MaxRSSBytes: spread(func(r Run) float64 { return float64(r.MaxRSSBytes) }),
	}
	if runs[0].Allocations != nil {
		a := spread(func(r Run) float64 { return float64(r.Allocations.TotalAllocBytes) })
		m := spread(func(r Run) float64 { return float64(r.Allocations.Mallocs) })
		s.TotalAllocBytes, s.Mallocs = &a, &m
	}
	return s
}

func mib(b float64) string { return fmt.Sprintf("%.1f MiB", b/(1<<20)) }

func allocLabel(m *MemStats) string {
	if m == nil {
		return "  allocations unavailable (not a -tags pprof build)"
	}
	return fmt.Sprintf("  allocated %s in %d allocations, %d GCs", mib(float64(m.TotalAllocBytes)), m.Mallocs, m.NumGC)
}

func firstLine(s string) string {
	if i := bytes.IndexByte([]byte(s), '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// requireEmpty refuses an output directory with entries, so no stale file
// sits beside a new record. A missing directory is fine.
func requireEmpty(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("%s is not empty; use a new or empty directory", dir)
	}
	return nil
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, raw, 0o644)
	})
}
