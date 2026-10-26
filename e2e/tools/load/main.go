// Command load measures what active Accounts do to the service, so public
// readiness rests on recorded numbers. It drives a disposable production-path
// deployment -- the `tools/qa` compiled HTTPS `flip web`, with its mail
// capture and a fake Wiki -- through two load profiles with a deterministic
// traffic shape, and prints a Markdown report the runbook records verbatim.
//
//	cd e2e
//	go run ./tools/load                    # the full rehearsal (about an hour)
//	go run ./tools/load -smoke             # a few minutes, proving the harness works
//	go run ./tools/load -out report.md     # also write the report to a file
//
// It is an operator-run rehearsal, not part of the automated suite: its
// numbers mean something only on the declared hardware (docs/deployment.md).
// No real Account, market API or mailbox is touched. It exits 1 when a gate
// fails, so a rehearsal script can stop on it; a gate that could not be
// measured is reported, not failed.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

func main() {
	opts := defaultOptions()
	var smoke bool
	var outPath string
	flag.BoolVar(&smoke, "smoke", false, "a reduced-duration run with 3 Accounts and a 20 s scheduler interval, to prove the harness works end to end")
	flag.StringVar(&opts.Profile, "profile", "all", "all, representative or resilience")
	flag.IntVar(&opts.Accounts, "accounts", opts.Accounts, "active Accounts")
	flag.DurationVar(&opts.Warmup, "warmup", opts.Warmup, "representative warm-up before the soak")
	flag.DurationVar(&opts.Soak, "soak", opts.Soak, "representative soak after warm-up")
	flag.DurationVar(&opts.Resilience, "resilience", opts.Resilience, "rate-limit-resilience phase")
	flag.DurationVar(&opts.Recovery, "recovery", opts.Recovery, "representative recovery after resilience")
	flag.IntVar(&opts.TickSeconds, "tick-seconds", opts.TickSeconds, "scheduler interval (FLIP_MARKET_TICK_SECONDS)")
	flag.StringVar(&opts.FlipBin, "bin", "", "prebuilt flip binary (default: $FLIP_BIN, else tools/qa builds <root>/bin/flip)")
	flag.StringVar(&opts.Root, "root", "", "repository root (default: walk up from the working directory)")
	flag.StringVar(&outPath, "out", "", "also write the report to this file")
	flag.BoolVar(&opts.Keep, "keep", false, "keep the workdir (journal, server log, backup) after exit")
	flag.Parse()
	if smoke {
		applySmoke(&opts, flagSet())
	}
	if err := opts.validate(); err != nil {
		fmt.Fprintf(os.Stderr, "load: %v\n", err)
		os.Exit(2)
	}
	code, err := rehearse(opts, os.Stdout, outPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load: %v\n", err)
		os.Exit(1)
	}
	os.Exit(code)
}

func defaultOptions() runOptions {
	return runOptions{
		Accounts:       25,
		TickSeconds:    300,
		Profile:        "all",
		Warmup:         10 * time.Minute,
		Soak:           30 * time.Minute,
		Resilience:     5 * time.Minute,
		Recovery:       5 * time.Minute,
		Representative: representativeShape(),
		Abusive:        resilienceShape(),
		HealthEvery:    2 * time.Second,
		MemoryEvery:    10 * time.Second,
		Log:            os.Stderr,
	}
}

// applySmoke shrinks every duration so the whole run, setup included, takes
// a few minutes, keeping any value the caller set explicitly. Three Accounts
// is what one address may register in an hour, so it runs anywhere.
func applySmoke(o *runOptions, set map[string]bool) {
	defaults := map[string]func(){
		"accounts":     func() { o.Accounts = 3 },
		"warmup":       func() { o.Warmup = 30 * time.Second },
		"soak":         func() { o.Soak = time.Minute },
		"resilience":   func() { o.Resilience = 30 * time.Second },
		"recovery":     func() { o.Recovery = 20 * time.Second },
		"tick-seconds": func() { o.TickSeconds = 20 },
	}
	for name, apply := range defaults {
		if !set[name] {
			apply()
		}
	}
	for _, s := range []*shape{&o.Representative, &o.Abusive} {
		s.BurstEvery = 20 * time.Second
		s.EvidenceEvery = 30 * time.Second
		s.IdleRecommendEvery = time.Minute
	}
	o.Representative.BurstSize = 2 * o.Accounts
	o.HealthEvery, o.MemoryEvery = time.Second, 2*time.Second
}

func flagSet() map[string]bool {
	set := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { set[f.Name] = true })
	return set
}

func (o *runOptions) validate() error {
	switch o.Profile {
	case "all", "representative", "resilience":
	default:
		return fmt.Errorf("-profile must be all, representative or resilience, not %q", o.Profile)
	}
	if o.Accounts < 1 || o.TickSeconds < 1 {
		return fmt.Errorf("-accounts and -tick-seconds must be positive")
	}
	o.Representative.Accounts, o.Abusive.Accounts = o.Accounts, o.Accounts
	if o.Root == "" {
		root, err := findRepoRoot()
		if err != nil {
			return err
		}
		o.Root = root
	}
	return nil
}

// rehearse runs once and writes the report, returning 1 when a gate failed.
func rehearse(opts runOptions, stdout io.Writer, outPath string) (int, error) {
	out, err := runRehearsal(opts)
	if err != nil {
		return 1, err
	}
	var buf bytes.Buffer
	writeReport(&buf, out, describeHost(os.TempDir()))
	if _, err := stdout.Write(buf.Bytes()); err != nil {
		return 1, err
	}
	if outPath != "" {
		if err := os.WriteFile(outPath, buf.Bytes(), 0o644); err != nil {
			return 1, err
		}
	}
	for _, g := range out.Report.Gates {
		if g.Verdict == verdictFail {
			return 1, nil
		}
	}
	return 0, nil
}

func findRepoRoot() (string, error) {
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
			return "", fmt.Errorf("could not find the repository root (a directory containing cmd/flip); pass -root")
		}
		dir = parent
	}
}
