package harness

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Result is what one CLI invocation produced.
type Result struct {
	// Stdout/Stderr have ANSI escape sequences stripped -- assert on these.
	Stdout string
	Stderr string
	// RawStdout/RawStderr keep the unmodified bytes, for a test that needs to
	// assert on styling itself.
	RawStdout string
	RawStderr string
	ExitCode  int
}

// flipBin returns the command (as argv) to exec for the `flip` CLI, from
// FLIP_BIN, split on spaces so a multi-word command works. Point FLIP_BIN at
// the Go rewrite's binary to run this same suite as its acceptance gate.
//
// When FLIP_BIN is unset, the default is effectively "uv run flip" -- but
// `uv run` alone only resolves the project from the current directory, and
// every test here runs the subprocess with cwd = a throwaway per-test
// Workdir (that isolation is the whole point: config.yaml/data/.cache all
// need to resolve relative to a sandbox, not the real repo). So the default
// adds `--project <repo root>`, found by walking up from this test binary's
// own working directory for the sibling `flip/` package + `pyproject.toml`
// -- `uv run --project X` resolves dependencies from X while leaving the
// subprocess's actual cwd (and therefore ./config.yaml, ./data/, ./.cache/)
// exactly as passed via exec.Cmd.Dir.
func flipBin() []string {
	raw := os.Getenv("FLIP_BIN")
	if raw != "" {
		return strings.Fields(raw)
	}
	root, err := findRepoRoot()
	if err != nil {
		// Fall back to a bare "uv run flip" -- will fail loudly with uv's
		// own "no pyproject.toml found" error if the cwd truly can't be
		// resolved, which is at least diagnosable.
		return []string{"uv", "run", "flip"}
	}
	return []string{"uv", "run", "--project", root, "flip"}
}

// findRepoRoot walks up from the current process's working directory
// looking for a directory that contains both a `flip/` subdirectory and a
// `pyproject.toml` -- the osrs-trader repo root, whose sibling is this
// `conformance/` module.
func findRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if fileExists(filepath.Join(dir, "pyproject.toml")) && dirExists(filepath.Join(dir, "flip")) {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", os.ErrNotExist
		}
		dir = parent
	}
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// Env returns the base environment every CLI/server invocation gets:
// os.Environ() plus the hermeticity seams (FLIP_API_BASE, FLIP_NOW) and
// display/locale pins (COLUMNS, NO_COLOR) and HOME repointed at the workdir
// (the plugin's Offer History File resolves under $HOME/.runelite/flipcopilot/).
func (w *Workdir) Env(apiBase string, now float64) []string {
	env := filterEnv(os.Environ(), colorForcingVars)
	env = append(env,
		"FLIP_API_BASE="+apiBase,
		"FLIP_NOW="+formatNow(now),
		"COLUMNS=200",
		"NO_COLOR=1",
		// rich decides on styling BEFORE it checks NO_COLOR: FORCE_COLOR (and
		// CLICOLOR_FORCE) make it emit SGR codes even into a pipe. A developer
		// with FORCE_COLOR set in their shell would otherwise get a different
		// suite result than one without -- and the failure mode is nasty,
		// because rich styles numbers separately from the words around them
		// ("700 committed" arrives as "\x1b[1;2m700\x1b[0m\x1b[2m committed"),
		// so a correct line fails a contiguous-substring assertion. TERM=dumb
		// is the belt to filterEnv's braces.
		"TERM=dumb",
		"HOME="+w.Dir,
	)
	return env
}

// colorForcingVars are dropped from the inherited environment so the suite's
// result never depends on the developer's shell. See Env.
var colorForcingVars = []string{"FORCE_COLOR", "CLICOLOR_FORCE", "CLICOLOR", "COLORTERM"}

// filterEnv returns env with every KEY=VALUE entry whose key is in drop removed.
func filterEnv(env []string, drop []string) []string {
	out := env[:0:0]
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		if slices.Contains(drop, key) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// ansiPattern matches ANSI escape sequences: SGR/CSI styling and the OSC 8
// hyperlinks rich wraps item names in. Stripped from captured output so tests
// assert on what a human reads, not on rich's byte-level styling decisions.
var ansiPattern = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)")

// StripANSI removes escape sequences from s.
func StripANSI(s string) string {
	return ansiPattern.ReplaceAllString(s, "")
}

func formatNow(now float64) string {
	return strconv.FormatFloat(now, 'f', -1, 64)
}

// Run execs the flip binary (FLIP_BIN, default "uv run flip") with args, cwd
// = this workdir, and env = Workdir.Env(apiBase, now). apiBase and now may
// be "" / 0 if the case under test doesn't need the fake wiki or a frozen
// clock (e.g. `flip run --help`); pass real values for anything that talks
// to the wiki or cares about wall-clock-derived output.
func (w *Workdir) Run(t *testing.T, apiBase string, now float64, args ...string) Result {
	t.Helper()
	return w.RunWithEnv(t, w.Env(apiBase, now), args...)
}

// RunWithEnv is Run with a caller-supplied environment, for cases that need
// to add/override an env var (e.g. re-injecting FLIP_NOW mid-test).
func (w *Workdir) RunWithEnv(t *testing.T, env []string, args ...string) Result {
	t.Helper()
	bin := flipBin()
	if len(bin) == 0 {
		t.Fatalf("FLIP_BIN resolved to an empty command")
	}
	fullArgs := append(append([]string{}, bin[1:]...), args...)
	cmd := exec.Command(bin[0], fullArgs...)
	cmd.Dir = w.Dir
	cmd.Env = env

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	exitCode := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			t.Fatalf("exec %v: %v (stderr: %s)", fullArgs, err, stderr.String())
		}
	}
	// Strip styling before handing output to assertions. Even with
	// FORCE_COLOR filtered and TERM=dumb, a future rich/typer version could
	// still decide to style; a black-box test should assert on the text a
	// human reads either way. RawStdout keeps the bytes for the rare case
	// that wants them.
	return Result{
		Stdout:    StripANSI(stdout.String()),
		Stderr:    StripANSI(stderr.String()),
		RawStdout: stdout.String(),
		RawStderr: stderr.String(),
		ExitCode:  exitCode,
	}
}

// RunTimed is Run but also returns how long the invocation took -- useful
// for asserting the ~4.5s retry-then-drop cost of an injected wiki failure
// actually happened (rather than the client silently not retrying).
func (w *Workdir) RunTimed(t *testing.T, apiBase string, now float64, args ...string) (Result, time.Duration) {
	t.Helper()
	start := time.Now()
	res := w.Run(t, apiBase, now, args...)
	return res, time.Since(start)
}

// MustRun runs and fails the test immediately if the exit code is nonzero.
func (w *Workdir) MustRun(t *testing.T, apiBase string, now float64, args ...string) Result {
	t.Helper()
	res := w.Run(t, apiBase, now, args...)
	if res.ExitCode != 0 {
		t.Fatalf("flip %v exited %d\nstdout:\n%s\nstderr:\n%s", args, res.ExitCode, res.Stdout, res.Stderr)
	}
	return res
}

// String is a debug helper for Result.
func (r Result) String() string {
	return fmt.Sprintf("exit=%d stdout=%q stderr=%q", r.ExitCode, r.Stdout, r.Stderr)
}
