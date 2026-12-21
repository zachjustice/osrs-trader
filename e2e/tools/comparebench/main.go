// Command comparebench times one fixed paired backtest comparison and
// compares its results across revisions (e2e/README.md, "Paired comparison
// benchmark").
//
//	go run ./tools/comparebench -out DIR [-repo CHECKOUT] [-bin FLIP] [-cold N] [-warm N] [-profile=false]
//	go run ./tools/comparebench diff [-tolerance REL] BASE CANDIDATE
//
// Its own test runs the workload once and checks it reaches every path the
// benchmark exists to time; timings are recorded, never asserted.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	os.Exit(cli(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func cli(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "diff" {
		return diffCmd(args[1:], stdout, stderr)
	}
	fs := flag.NewFlagSet("comparebench", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o options
	fs.StringVar(&o.Out, "out", "", "result directory, missing or empty (required)")
	fs.StringVar(&o.Repo, "repo", "", "checkout to build with -tags pprof (default: this one)")
	fs.StringVar(&o.Bin, "bin", "", "measure this flip binary instead of building one; allocations and profiles need a -tags pprof build")
	fs.IntVar(&o.Cold, "cold", 3, "runs each in a fresh copy of the workload")
	fs.IntVar(&o.Warm, "warm", 3, "runs reusing the last cold run's workload directory")
	fs.BoolVar(&o.Profile, "profile", true, "one more fresh run writing CPU and heap profiles, timed apart")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if o.Out == "" || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: comparebench -out DIR [flags], or comparebench diff BASE CANDIDATE")
		return 2
	}
	root, err := repoRoot()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	o.Root = root
	if o.Repo == "" {
		o.Repo = root
	}
	rec, err := bench(ctx, o, stderr)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	printRecord(rec, o.Out, stdout)
	return 0
}

func diffCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("comparebench diff", flag.ContinueOnError)
	fs.SetOutput(stderr)
	tol := fs.Float64("tolerance", 0, "relative difference two numbers may have and still match (default exact)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 2 {
		fmt.Fprintln(stderr, "usage: comparebench diff [-tolerance REL] BASE CANDIDATE (result or export directories)")
		return 2
	}
	same, err := compareSides(fs.Arg(0), fs.Arg(1), *tol, stdout)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if !same {
		return 1
	}
	return 0
}

func printRecord(r *Record, out string, w io.Writer) {
	fmt.Fprintf(w, "workload %s   code version %s\n", r.Workload, r.CodeVersion)
	fmt.Fprintf(w, "build    %s\n", r.Build.Label())
	m := r.Machine
	if m.CPU == "" {
		m.CPU = "unknown CPU"
	}
	fmt.Fprintf(w, "machine  %s/%s %s, %d logical CPUs, %s; %s\n", m.OS, m.Arch, m.CPU, m.LogicalCPUs, mib(float64(m.MemoryBytes)), m.Kernel)
	for _, phase := range []string{"cold", "warm"} {
		s, ok := r.Summary[phase]
		if !ok {
			continue
		}
		fmt.Fprintf(w, "%-5s x%d  wall %.2fs  cpu %.2fs  max RSS %s (median; min..max wall %.2f..%.2fs)",
			phase, s.Runs, s.WallSeconds[1], s.CPUSeconds[1], mib(s.MaxRSSBytes[1]), s.WallSeconds[0], s.WallSeconds[2])
		if s.TotalAllocBytes != nil {
			fmt.Fprintf(w, "  allocated %s in %.0f allocations", mib(s.TotalAllocBytes[1]), s.Mallocs[1])
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintf(w, "record   %s\n", filepath.Join(out, "bench.json"))
	for _, run := range r.Runs {
		if run.Phase == "profile" {
			fmt.Fprintf(w, "profiles go tool pprof -top %s %s\n", r.Build.Binary, run.Profiles[0])
			fmt.Fprintf(w, "         go tool pprof -top -sample_index=alloc_space %s %s\n", r.Build.Binary, run.Profiles[1])
		}
	}
}

// repoRoot walks up from the working directory to the checkout holding
// cmd/flip, the one whose hook and workload every run uses.
func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if info, err := os.Stat(filepath.Join(dir, "cmd", "flip")); err == nil && info.IsDir() {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("comparebench: no checkout with cmd/flip above the working directory")
		}
		dir = parent
	}
}
