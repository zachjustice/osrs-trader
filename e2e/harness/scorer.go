package harness

// scorer.go starts `flip scorer`, the market scorer that publishes each
// generation to a file (ADR 0021): beside `flip web` (StartWeb) or by itself
// (StartScorer). A test observes it only from outside the process -- what it
// logs and the highest generation number it records beside the generation
// file, or what `flip web` serves from it -- because this module never
// imports flip's packages to decode a generation.

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness/hermetic"
)

// ScorerProcess is a `flip scorer` started by StartScorer. Stop (SIGINT),
// Signal, Exited and ExitErr are the embedded supervisor's.
type ScorerProcess struct {
	*hermetic.WebProcess
}

// Stdout/Stderr return everything the process has printed so far, with ANSI
// escapes stripped. Its log lines, one per market pass and one per
// published generation, are on Stderr.
func (p *ScorerProcess) Stdout() string { return StripANSI(p.WebProcess.Stdout()) }
func (p *ScorerProcess) Stderr() string { return StripANSI(p.WebProcess.Stderr()) }

// StartScorer starts `flip scorer` in this workdir against apiBase at now
// (Workdir.Env), applies env on top, and returns once it has said where it
// publishes. It publishes into GenerationDir unless env names another
// FLIP_GENERATION_DIR. The process is stopped when the test ends.
func (w *Workdir) StartScorer(t *testing.T, apiBase string, now float64, env map[string]string) *ScorerProcess {
	t.Helper()
	cmdEnv := w.Env(apiBase, now)
	for k, v := range env {
		cmdEnv = replaceEnv(cmdEnv, k, v)
	}
	return w.startScorer(t, cmdEnv)
}

// startScorer starts `flip scorer` in this workdir under the complete
// environment cmdEnv.
func (w *Workdir) startScorer(t *testing.T, cmdEnv []string) *ScorerProcess {
	t.Helper()
	out := &hermetic.LockedBuffer{}
	proc, err := hermetic.StartWeb(hermetic.WebOptions{
		Argv: append(append([]string{}, flipBin()...), "scorer"),
		Dir:  w.Dir,
		Env:  cmdEnv,
		Tee:  out,
		Ready: func() error {
			if !strings.Contains(out.String(), "publishing generations to") {
				return errors.New("not started")
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(proc.Stop)
	return &ScorerProcess{WebProcess: proc}
}

// GenerationDir is where `flip scorer` and `flip web` find generations in
// this workdir when FLIP_GENERATION_DIR is unset.
func (w *Workdir) GenerationDir() string { return w.Path("data", "generations") }

// PublishedGeneration is the highest generation number recorded in
// GenerationDir, zero before the first publication.
func (w *Workdir) PublishedGeneration(t *testing.T) uint64 {
	t.Helper()
	raw, err := os.ReadFile(w.Path("data", "generations", "published"))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatalf("read published generation: %v", err)
	}
	n, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		t.Fatalf("published generation %q: %v", raw, err)
	}
	return n
}

// WaitForPublishedGeneration waits until p has published generation atLeast
// or later -- GenerationDir records the number and p has logged the
// publication, which it does only once the generation file is in place --
// and returns that number. It fails the test if that takes longer than
// timeout or the scorer exits first.
func (w *Workdir) WaitForPublishedGeneration(t *testing.T, p *ScorerProcess, atLeast uint64, timeout time.Duration) uint64 {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if n := w.PublishedGeneration(t); n >= atLeast && strings.Contains(p.Stderr(), fmt.Sprintf("published generation %d: ", n)) {
			return n
		}
		select {
		case <-p.Exited():
			t.Fatalf("flip scorer exited before publishing generation %d:\n%s", atLeast, p.Output())
		case <-time.After(25 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatalf("flip scorer published no generation %d within %s:\n%s", atLeast, timeout, p.Output())
		}
	}
}
