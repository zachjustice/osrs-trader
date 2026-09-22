package harness

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Result is what one CLI invocation produced.
type Result struct {
	// Stdout/Stderr have ANSI escape sequences stripped -- assert on these.
	Stdout   string
	Stderr   string
	ExitCode int
}

// flipBin returns the command (as argv) to exec for the `flip` CLI, from
// FLIP_BIN, split on spaces so a multi-word command works. Point FLIP_BIN at
// a prebuilt binary (e.g. bin/flip) to skip the one-time compile below.
//
// When FLIP_BIN is unset, the default builds `cmd/flip` once into a temp
// binary (buildDefaultBin, memoized for the whole test process) and execs
// that. `go run` was tried first and rejected: `go run <path>` still
// resolves module context from the process's *current* working directory,
// not from the target path, and every test here runs the subprocess with
// cwd = a throwaway per-test Workdir (that isolation is the whole point:
// config.yaml/data/.cache all need to resolve relative to a sandbox, not the
// real repo) -- so `go run` fails with "go.mod file not found" the moment
// cwd is outside the module. Building once up front sidesteps the problem
// entirely and is also faster than re-invoking the Go toolchain per test.
func flipBin() []string {
	raw := os.Getenv("FLIP_BIN")
	if raw != "" {
		return strings.Fields(raw)
	}
	return []string{buildDefaultBinOnce()}
}

var buildDefaultBinOnce = sync.OnceValue(buildDefaultBin)

// buildDefaultBin compiles cmd/flip into a temp file and returns its path,
// or calls log.Fatal-equivalent (os.Exit via panic recovery isn't available
// this early, so it prints and exits) if the repo root can't be found or
// the build fails -- there is no sane fallback once `go run` is off the
// table, and failing fast beats every test in the suite independently
// hitting the same build error.
func buildDefaultBin() string {
	root, err := findRepoRoot()
	if err != nil {
		fmt.Fprintln(os.Stderr, "harness: could not find repo root (a directory containing cmd/flip) to build the default flip binary; set FLIP_BIN to a prebuilt binary instead")
		os.Exit(1)
	}
	out := filepath.Join(os.TempDir(), fmt.Sprintf("flip-e2e-%d", os.Getpid()))
	cmd := exec.Command("go", "build", "-o", out, filepath.Join(root, "cmd", "flip"))
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "harness: go build ./cmd/flip failed: %v\n%s\n", err, stderr.String())
		os.Exit(1)
	}
	return out
}

// findRepoRoot walks up from the current process's working directory
// looking for a directory that contains a `cmd/flip` subdirectory -- the
// osrs-trader repo root, whose sibling is this `e2e/` module.
func findRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if dirExists(filepath.Join(dir, "cmd", "flip")) {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", os.ErrNotExist
		}
		dir = parent
	}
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
	env := filterEnv(os.Environ(), isolatedEnvVars)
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

// isolatedEnvVars are dropped from the inherited environment so the suite's
// result never depends on the developer's shell. See Env.
var isolatedEnvVars = []string{
	"FORCE_COLOR", "CLICOLOR_FORCE", "CLICOLOR", "COLORTERM",
	// Never let a developer's temporary localhost compatibility mode turn an
	// unrelated compiled-server test into the insecure adapter. A test that
	// exercises it supplies the variable explicitly through RunRawEnv.
	"FLIP_WEB_LOCAL_USER_ID",
}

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

// Run execs the flip binary (FLIP_BIN, default a temp binary built from
// ./cmd/flip -- see flipBin) with args, cwd
// = this workdir, and env = Workdir.Env(apiBase, now). apiBase and now may
// be "" / 0 if the case under test doesn't need the fake wiki or a frozen
// clock (e.g. `flip run --help`); pass real values for anything that talks
// to the wiki or cares about wall-clock-derived output.
func (w *Workdir) Run(t *testing.T, apiBase string, now float64, args ...string) Result {
	t.Helper()
	return w.RunStdin(t, nil, apiBase, now, args...)
}

// RunStdin is Run with standard input attached to stdin's bytes (nil means
// no input at all, i.e. an immediately-closed pipe -- not the developer's
// terminal, which would hang the suite).
//
// This is the seam for a command that must NOT take a value on the command
// line: `flip accounts bootstrap` reads its password from standard input
// precisely so it never reaches argv, and a harness that could only pass
// arguments would have had to defeat that property to test it.
func (w *Workdir) RunStdin(t *testing.T, stdin []byte, apiBase string, now float64, args ...string) Result {
	t.Helper()
	cmd, stdout, stderr := w.command(t, apiBase, now, args...)
	cmd.Stdin = bytes.NewReader(stdin)
	return result(t, cmd, cmd.Run(), stdout, stderr)
}

// ownerScopedCommands are the `flip` subcommands that read or write
// personal journal records and therefore require an explicit `--user`.
// Market-only commands (collect, backtest, explain) are absent on purpose:
// the market cache has no owner, and adding one to those commands would be
// inventing a requirement the product does not have.
//
// `web` is absent for a third reason: it takes no `--user` at all and
// never will (see cli_web_test.go and web.go's StartWeb) -- it is
// configured through FLIP_WEB_* environment variables, and every personal
// route it registers is denied regardless of any argv it is given.
var ownerScopedCommands = map[string]bool{
	"run":            true,
	"grade":          true,
	"calibrate-fill": true,
}

// withDefaultOwner appends `--user DefaultOwnerID` to an owner-scoped
// invocation that did not name an owner itself.
//
// Ordinary tests get the flag for free, so the suite reads as "what does
// this command do", not "remember to pass --user". A test ABOUT owner
// validation passes its own --user (including a malformed one) and this
// leaves it alone, or uses RunRaw to send an argv with no owner at all.
func withDefaultOwner(args []string) []string {
	if len(args) == 0 || !ownerScopedCommands[args[0]] {
		return args
	}
	if namesAnOwner(args) {
		return args
	}
	return append(append([]string{}, args...), "--user", DefaultOwnerID)
}

// namesAnOwner reports whether an argv already carries a --user flag.
func namesAnOwner(args []string) bool {
	for _, a := range args {
		if a == "--user" || strings.HasPrefix(a, "--user=") {
			return true
		}
	}
	return false
}

// RunRaw is Run with the argv passed through EXACTLY as given -- no default
// owner appended. It is how a test observes what happens when a command
// that needs an account is not given one.
func (w *Workdir) RunRaw(t *testing.T, apiBase string, now float64, args ...string) Result {
	t.Helper()
	cmd, stdout, stderr := w.commandRaw(t, apiBase, now, args...)
	cmd.Stdin = bytes.NewReader(nil)
	return result(t, cmd, cmd.Run(), stdout, stderr)
}

// RunRawEnv is RunRaw with explicit environment overrides. It is reserved for
// black-box cases that need to trap an operating-system integration seam such
// as SQLite's temporary-file directory.
func (w *Workdir) RunRawEnv(t *testing.T, overrides map[string]string, apiBase string, now float64, args ...string) Result {
	t.Helper()
	cmd, stdout, stderr := w.commandRaw(t, apiBase, now, args...)
	for key, value := range overrides {
		cmd.Env = replaceEnv(cmd.Env, key, value)
	}
	cmd.Stdin = bytes.NewReader(nil)
	return result(t, cmd, cmd.Run(), stdout, stderr)
}

func replaceEnv(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, prefix) {
			out = append(out, entry)
		}
	}
	return append(out, prefix+value)
}

// command builds the exec.Cmd one invocation runs, with cwd and env already
// pointed at this workdir's sandbox and its output captured, and with the
// default owner supplied for owner-scoped subcommands. Callers attach
// standard input and then either Run (RunStdin) or Start (StartStdinPipe) it.
func (w *Workdir) command(t *testing.T, apiBase string, now float64, args ...string) (*exec.Cmd, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	owned := withDefaultOwner(args)
	if len(owned) > len(args) {
		// The owner this harness just supplied has to exist: the CLI
		// validates --user against the journal before it does any personal
		// work, exactly as an operator would want. Seeding it here keeps
		// that validation real (a test CAN still pass an unknown id) while
		// leaving ordinary tests free of account setup they are not about.
		w.SeedDefaultOwner(t)
	}
	return w.commandRaw(t, apiBase, now, owned...)
}

func (w *Workdir) commandRaw(t *testing.T, apiBase string, now float64, args ...string) (*exec.Cmd, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	bin := flipBin()
	if len(bin) == 0 {
		t.Fatalf("FLIP_BIN resolved to an empty command")
	}
	fullArgs := append(append([]string{}, bin[1:]...), args...)
	cmd := exec.Command(bin[0], fullArgs...)
	cmd.Dir = w.Dir
	cmd.Env = w.Env(apiBase, now)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	return cmd, &stdout, &stderr
}

// result turns a finished exec.Cmd into a Result, failing the test on any
// failure that isn't the process exiting nonzero.
func result(t *testing.T, cmd *exec.Cmd, err error, stdout, stderr *bytes.Buffer) Result {
	t.Helper()
	exitCode := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else {
			t.Fatalf("exec %v: %v (stderr: %s)", cmd.Args, err, stderr.String())
		}
	}
	// Strip styling before handing output to assertions. Even with
	// FORCE_COLOR filtered and TERM=dumb, a future rich/typer version could
	// still decide to style; a black-box test should assert on the text a
	// human reads either way.
	return Result{
		Stdout:   StripANSI(stdout.String()),
		Stderr:   StripANSI(stderr.String()),
		ExitCode: exitCode,
	}
}

// Process is a flip invocation that is still running, with its standard
// input still open. It exists for the two things a finished process cannot
// show: what the OS process listing says about the live command line, and
// what happens when several invocations are released onto the same database
// at once.
type Process struct {
	// PID is the live process id, for inspecting the OS process listing.
	PID int

	t      *testing.T
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bytes.Buffer
	stderr *bytes.Buffer
}

// StartStdinPipe starts flip with a writable standard input and returns
// before it finishes. A command that reads standard input to end-of-input
// blocks until CloseStdin, which is what makes it observable while alive --
// and what lets a test line several invocations up and release them together.
func (w *Workdir) StartStdinPipe(t *testing.T, apiBase string, now float64, args ...string) *Process {
	t.Helper()
	cmd, stdout, stderr := w.command(t, apiBase, now, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %v: %v", cmd.Args, err)
	}
	p := &Process{PID: cmd.Process.Pid, t: t, cmd: cmd, stdin: stdin, stdout: stdout, stderr: stderr}
	t.Cleanup(func() {
		stdin.Close()
		_ = cmd.Wait()
	})
	return p
}

// Write sends bytes to the running process's standard input WITHOUT closing
// it, so a process reading to end-of-input stays blocked.
func (p *Process) Write(b []byte) {
	p.t.Helper()
	if _, err := p.stdin.Write(b); err != nil {
		p.t.Fatalf("write stdin: %v", err)
	}
}

// CloseStdin closes standard input, releasing a command that is reading to
// end-of-input.
func (p *Process) CloseStdin() {
	p.t.Helper()
	if err := p.stdin.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
		p.t.Fatalf("close stdin: %v", err)
	}
}

// Wait blocks until the process exits and returns what it produced. The
// t.Cleanup StartStdinPipe registered makes a second Wait harmless.
func (p *Process) Wait() Result {
	p.t.Helper()
	return result(p.t, p.cmd, p.cmd.Wait(), p.stdout, p.stderr)
}

// ProcessArgs returns what the operating system's process listing reports as
// pid's command line, or "" once the process has exited. This is how a test
// proves a secret is absent from argv as the KERNEL sees it, rather than
// merely absent from the arguments the harness itself passed.
func ProcessArgs(t *testing.T, pid int) string {
	t.Helper()
	out, err := exec.Command("ps", "-o", "args=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		// A process that has already exited is a `ps` failure, not a test
		// failure -- the caller decides whether it needed a sample.
		return ""
	}
	return strings.TrimSpace(string(out))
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
