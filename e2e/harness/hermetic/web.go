package hermetic

// web.go supervises one compiled `flip web` process: start it, wait until it
// answers, tell a caller what it printed, and stop it the way a terminal
// would. The harness supervises `flip scorer` with it too: only the
// readiness probe differs.
//
// It lives here rather than in either caller because both need exactly this
// and neither needs it differently. The e2e harness wraps it per test
// (harness/web.go); the manual QA launcher wraps it per run
// (e2e/tools/qa/session.go). What they genuinely disagree about is only the
// readiness probe -- the suite drives a skip-verify client, the launcher one
// that trusts the session's certificate and nothing else -- so that is the one
// thing StartWeb takes as a function instead of deciding itself.

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// LockedBuffer is an io.Writer that can be read while something else writes
// to it -- a subprocess's output stream, above all.
type LockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *LockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// String returns everything written so far.
func (l *LockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// SynchronizeWriter serializes writes to a log shared by a child and its
// launcher, including writes from both subprocess streams.
func SynchronizeWriter(w io.Writer) io.Writer { return &lockedWriter{w: w} }

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// WebOptions is one `flip web` invocation.
type WebOptions struct {
	// Argv is the command to run, already including the "web" subcommand. It
	// is a slice rather than a path so a multi-word runner still works.
	Argv []string
	// Dir is the working directory, which is what decides where the relative
	// data/journal.db the server opens resolves to.
	Dir string
	// Env is the complete environment, replacing rather than extending the
	// current process's.
	Env []string
	// Ready reports whether the deployment is answering yet. StartWeb calls
	// it until it returns nil, the process exits, or Timeout passes; a
	// non-nil error simply means "not yet".
	Ready func() error
	// Timeout bounds the wait for Ready. Zero means DefaultReadyTimeout.
	Timeout time.Duration
	// Tee, when set, also receives everything the process writes to either
	// stream, interleaved in arrival order. It must be safe for concurrent
	// writes. Use Stdout or Stderr to inspect a single stream.
	Tee io.Writer
}

// DefaultReadyTimeout is how long StartWeb waits for a deployment to answer
// when WebOptions.Timeout is zero.
const DefaultReadyTimeout = 20 * time.Second

const (
	readinessPollInterval = 25 * time.Millisecond
	processStopTimeout    = 5 * time.Second
)

// QA starts up to three children with a bounded readiness probe each. Its
// parent process uses prebuilt assets and binaries, and budgets every attempt
// including a final probe, stopping all three children, and setup overhead.
const (
	QAStartupAttempts = 4
	QAProbeTimeout    = 2 * time.Second
	QAStartupTimeout  = QAStartupAttempts*3*(DefaultReadyTimeout+QAProbeTimeout+readinessPollInterval+processStopTimeout) + 10*time.Second
)

// WebProcess is a started `flip web` that, per StartWeb, is already answering.
type WebProcess struct {
	cmd     *exec.Cmd
	stdout  *LockedBuffer
	stderr  *LockedBuffer
	exited  chan struct{}
	exitErr error
}

// StartWeb starts the process and blocks until opts.Ready succeeds. It stops
// the process itself on any failure, so a caller only owns Stop on success.
//
// A process that exited is reported as such, with everything it printed: that
// is nearly always the real diagnosis (a port already in use, a refused
// deployment setting), and it is strictly more useful than a timeout.
func StartWeb(opts WebOptions) (*WebProcess, error) {
	if len(opts.Argv) == 0 {
		return nil, fmt.Errorf("StartWeb needs a command to run")
	}
	if opts.Ready == nil {
		return nil, fmt.Errorf("StartWeb needs a readiness probe")
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = DefaultReadyTimeout
	}

	p := &WebProcess{
		stdout: &LockedBuffer{},
		stderr: &LockedBuffer{},
		exited: make(chan struct{}),
	}
	cmd := exec.Command(opts.Argv[0], opts.Argv[1:]...)
	cmd.Dir = opts.Dir
	cmd.Env = opts.Env
	cmd.Stdout, cmd.Stderr = p.stdout, p.stderr
	if opts.Tee != nil {
		cmd.Stdout = io.MultiWriter(p.stdout, opts.Tee)
		cmd.Stderr = io.MultiWriter(p.stderr, opts.Tee)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", strings.Join(opts.Argv, " "), err)
	}
	p.cmd = cmd
	go func() {
		p.exitErr = cmd.Wait()
		close(p.exited)
	}()

	deadline := time.Now().Add(timeout)
	var lastProbeErr error
	for time.Now().Before(deadline) {
		lastProbeErr = opts.Ready()
		select {
		case <-p.exited:
			return nil, fmt.Errorf("%s exited before it became reachable (%v); last readiness probe: %v\n%s",
				opts.Argv[0], p.ExitErr(), lastProbeErr, p.Output())
		default:
		}
		if lastProbeErr == nil {
			return p, nil
		}
		time.Sleep(readinessPollInterval)
	}
	p.Stop()
	return nil, fmt.Errorf("%s never became reachable within %s (exit: %v); last readiness probe: %v\n%s",
		opts.Argv[0], timeout, p.ExitErr(), lastProbeErr, p.Output())
}

// Stop terminates the process gracefully -- SIGINT, matching cmd/flip/web.go's
// own signal.NotifyContext shutdown path -- and waits for it, falling back to
// Kill if it does not leave promptly. It is safe to call more than once.
func (p *WebProcess) Stop() {
	if p.cmd == nil || p.cmd.Process == nil {
		return
	}
	_ = p.cmd.Process.Signal(os.Interrupt)
	select {
	case <-p.exited:
	case <-time.After(processStopTimeout):
		_ = p.cmd.Process.Kill()
		<-p.exited
	}
}

// Signal sends sig to the live process, so a caller can stop it the way a
// service manager would (SIGTERM) rather than the way Stop does.
func (p *WebProcess) Signal(sig os.Signal) error {
	if p.cmd == nil || p.cmd.Process == nil {
		return fmt.Errorf("no process to signal")
	}
	return p.cmd.Process.Signal(sig)
}

// Stdout and Stderr return everything the process has written to each stream
// so far, unmodified.
func (p *WebProcess) Stdout() string { return p.stdout.String() }
func (p *WebProcess) Stderr() string { return p.stderr.String() }

// Output is both streams, labelled -- what to put in an error message when
// which stream said it does not matter.
func (p *WebProcess) Output() string {
	out, err := strings.TrimSpace(p.Stdout()), strings.TrimSpace(p.Stderr())
	switch {
	case out == "" && err == "":
		return "(the process printed nothing)"
	case err == "":
		return out
	case out == "":
		return err
	}
	return out + "\n" + err
}

// PID is the live process id, or 0 once the process has been reaped. It is
// what an OS-process-listing assertion needs.
func (p *WebProcess) PID() int {
	if p.cmd == nil || p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

// Exited closes when the process has been reaped, and ExitErr is why it left.
// Together they let a caller notice a server that died on its own rather than
// waiting on it forever.
func (p *WebProcess) Exited() <-chan struct{} { return p.exited }

// ExitErr is meaningful only once Exited is closed.
func (p *WebProcess) ExitErr() error { return p.exitErr }
