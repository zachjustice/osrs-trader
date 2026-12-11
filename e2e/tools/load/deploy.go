package main

// deploy.go stands up the local target: the QA launcher's compiled HTTPS
// `flip web` (tools/qa -json, so the server is configured exactly as for
// manual QA), pointed at the shifted fake Wiki, in a workdir this tool
// creates and removes.

import (
	"bufio"
	"bytes"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

// deployConfig is the operator configuration the deployment serves: two
// tiers and no floors, so the recorded market has advice for every Account
// (the same operating point as the multi-Account lifecycle journey).
const deployConfig = `trade_horizon_minutes:
  - 240
  - 480
default_trade_horizon_minutes: 480
members: true
min_profit_per_slot: 0
min_net_margin: 0
`

type qaEvent struct {
	Event       string `json:"event"`
	BaseURL     string `json:"base_url"`
	CertFile    string `json:"cert_file"`
	Dir         string `json:"dir"`
	JournalPath string `json:"journal_path"`
	FlipBin     string `json:"flip_bin"`
}

type deployment struct {
	root        string
	work        string
	BaseURL     string
	CertFile    string
	Dir         string
	JournalPath string
	FlipBin     string
	ServerPID   int
	ScorerPID   int
	Wiki        *shiftedWiki
	TickSeconds int

	qa            *exec.Cmd
	serverLogPath string
	exited        chan struct{}
	kit           backupKit
	roots         *x509.CertPool
}

type deployOptions struct {
	Root        string
	FlipBin     string
	TickSeconds int
	WikiCorpus  string
	MarketDB    string
	ConfigFile  string
	Keep        bool
	Log         io.Writer
}

func startDeployment(opts deployOptions) (*deployment, error) {
	d := &deployment{root: opts.Root, TickSeconds: opts.TickSeconds, exited: make(chan struct{})}
	var err error
	if d.work, err = os.MkdirTemp("", "flip-load-"); err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			d.stop(opts.Keep)
		}
	}()
	qaBin := filepath.Join(d.work, "qa")
	fmt.Fprintf(opts.Log, "building tools/qa\n")
	build := exec.Command("go", "build", "-o", qaBin, "./tools/qa")
	build.Dir = filepath.Join(opts.Root, "e2e")
	if out, err := build.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("go build ./tools/qa: %w\n%s", err, out)
	}
	corpus := opts.WikiCorpus
	if corpus == "" {
		corpus = filepath.Join(opts.Root, "e2e", "testdata", "wiki")
	}
	if d.Wiki, err = startShiftedWiki(corpus); err != nil {
		return nil, fmt.Errorf("start the fake Wiki: %w", err)
	}
	deployDir := filepath.Join(d.work, "deploy")
	if err := os.MkdirAll(deployDir, 0o700); err != nil {
		return nil, err
	}
	if opts.MarketDB != "" {
		fmt.Fprintf(opts.Log, "seeding market.db from %s\n", opts.MarketDB)
		dst := filepath.Join(deployDir, "data", "market.db")
		if err := seedMarket(opts.MarketDB, dst, d.Wiki.capturedAt, d.Wiki.shift()); err != nil {
			return nil, fmt.Errorf("seed market.db: %w", err)
		}
	}
	config := []byte(deployConfig)
	if opts.ConfigFile != "" {
		if config, err = os.ReadFile(opts.ConfigFile); err != nil {
			return nil, fmt.Errorf("read -config: %w", err)
		}
	}
	if err := os.WriteFile(filepath.Join(deployDir, "config.yaml"), config, 0o600); err != nil {
		return nil, err
	}
	args := []string{"-json", "-addr", "127.0.0.1:0", "-dir", deployDir, "-root", opts.Root}
	if opts.FlipBin != "" {
		args = append(args, "-bin", opts.FlipBin)
	}
	d.qa = exec.Command(qaBin, args...)
	d.qa.Env = append(os.Environ(),
		"FLIP_API_BASE="+d.Wiki.BaseURL(),
		"FLIP_MARKET_TICK_SECONDS="+strconv.Itoa(opts.TickSeconds))
	stdout, err := d.qa.StdoutPipe()
	if err != nil {
		return nil, err
	}
	d.serverLogPath = filepath.Join(d.work, "server.log")
	logFile, err := os.Create(d.serverLogPath)
	if err != nil {
		return nil, err
	}
	d.qa.Stderr = logFile
	fmt.Fprintf(opts.Log, "starting the QA deployment (server output: %s)\n", d.serverLogPath)
	if err := d.qa.Start(); err != nil {
		logFile.Close()
		return nil, err
	}
	ready := make(chan qaEvent, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 1<<20), 1<<20)
		for scanner.Scan() {
			var ev qaEvent
			if json.Unmarshal(scanner.Bytes(), &ev) == nil && ev.Event == "ready" {
				ready <- ev
			}
		}
	}()
	go func() {
		_ = d.qa.Wait()
		logFile.Close()
		close(d.exited)
	}()
	select {
	case ev := <-ready:
		d.BaseURL, d.CertFile, d.Dir, d.JournalPath, d.FlipBin = ev.BaseURL, ev.CertFile, ev.Dir, ev.JournalPath, ev.FlipBin
		d.roots = x509.NewCertPool()
		if !d.roots.AppendCertsFromPEM(mustRead(d.CertFile)) {
			return nil, fmt.Errorf("%s holds no certificate", d.CertFile)
		}
	case <-d.exited:
		return nil, fmt.Errorf("the QA launcher exited before it was ready:\n%s", tail(d.serverLogPath, 40))
	case <-time.After(5 * time.Minute):
		return nil, errors.New("the QA launcher was not ready after 5 minutes")
	}
	d.ServerPID, _ = childPID(d.qa.Process.Pid, filepath.Base(d.FlipBin), "web")
	d.ScorerPID, _ = childPID(d.qa.Process.Pid, filepath.Base(d.FlipBin), "scorer")
	// Prepared now so a measured backup times the backup alone.
	if d.kit, err = d.prepareBackup(); err != nil {
		return nil, fmt.Errorf("prepare the backup: %w", err)
	}
	ok = true
	return d, nil
}

func (d *deployment) baseURL() string       { return d.BaseURL }
func (d *deployment) loopbackSources() bool { return true }
func (d *deployment) wiki() *shiftedWiki    { return d.Wiki }
func (d *deployment) host() hostInfo        { return describeHost(localRunner, d.Dir) }

func (d *deployment) rootCAs() *x509.CertPool { return d.roots }

func (d *deployment) describe() string {
	return fmt.Sprintf("`tools/qa` compiled HTTPS `flip web` and `flip scorer` (%s) at %s, fake Wiki", d.FlipBin, d.BaseURL)
}

// testAccounts provisions through the deployment's own binary, beside the
// running server, exactly as an operator does on the production host.
func (d *deployment) testAccounts(n int) ([]credential, error) {
	cmd := exec.Command(d.FlipBin, "accounts", "create-test", "--count", strconv.Itoa(n))
	cmd.Dir = d.Dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("flip accounts create-test: %w: %s", err, stderr.String())
	}
	return parseCredentials(out, n)
}

// administrator grants the first Account the role in the disposable journal,
// the host-side step docs/account-administration.md describes; there is no
// route for it.
func (d *deployment) administrator(accounts []*account) (*account, func() error, error) {
	if err := d.grantAdministrator(accounts[0].userID); err != nil {
		return nil, nil, fmt.Errorf("grant the administrator role: %w", err)
	}
	return accounts[0], func() error { return nil }, nil
}

// memory reads flip web and the scorer, both of which the QA launcher must
// have started.
func (d *deployment) memory() (rssSample, error) {
	if d.ServerPID == 0 || d.ScorerPID == 0 {
		return rssSample{}, errors.New("the flip web or flip scorer process was not found under the QA launcher")
	}
	web, err := readProcess(d.ServerPID)
	if err != nil {
		return rssSample{}, fmt.Errorf("flip web: %w", err)
	}
	scorer, err := readProcess(d.ScorerPID)
	if err != nil {
		return rssSample{}, fmt.Errorf("flip scorer: %w", err)
	}
	return bothProcesses(web, scorer), nil
}

func (d *deployment) stop(keep bool) {
	if d.qa != nil && d.qa.Process != nil {
		_ = d.qa.Process.Signal(syscall.SIGTERM)
		select {
		case <-d.exited:
		case <-time.After(30 * time.Second):
			_ = d.qa.Process.Kill()
			<-d.exited
		}
	}
	if d.Wiki != nil {
		d.Wiki.Close()
	}
	if !keep && d.work != "" {
		_ = os.RemoveAll(d.work)
	}
}

func (d *deployment) grantAdministrator(userID string) error {
	return d.withJournal(func(db *sql.DB) error {
		res, err := db.Exec(`UPDATE users SET role = 'admin' WHERE user_id = ?`, userID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return fmt.Errorf("no Account %s in the journal", userID)
		}
		return nil
	})
}

// integrity runs SQLite's full integrity check on the live journal.
func (d *deployment) integrity() (string, error) {
	var lines []string
	err := d.withJournal(func(db *sql.DB) error {
		rows, err := db.Query(`PRAGMA integrity_check`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				return err
			}
			lines = append(lines, line)
		}
		return rows.Err()
	})
	return strings.Join(lines, "; "), err
}

func (d *deployment) withJournal(f func(*sql.DB) error) error {
	db, err := sql.Open("sqlite", "file:"+d.JournalPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer db.Close()
	return f(db)
}

// backupKit is what `flip journal backup` needs: an empty Deletion receipt
// ledger and one throwaway age recipient, both outside the journal directory.
// priority prefixes the command so the backup runs as the host's unit does.
type backupKit struct {
	ledger, recipients, out string
	priority                []string
}

func (d *deployment) prepareBackup() (backupKit, error) {
	dir := filepath.Join(d.work, "backup")
	k := backupKit{ledger: filepath.Join(dir, "deletion-ledger.json"), recipients: filepath.Join(dir, "recipients.txt"), out: filepath.Join(dir, "out")}
	if err := os.MkdirAll(k.out, 0o700); err != nil {
		return k, err
	}
	identity := filepath.Join(dir, "identity.txt")
	keygen := exec.Command("go", "tool", "age-keygen", "-o", identity)
	keygen.Dir = d.root
	if out, err := keygen.CombinedOutput(); err != nil {
		return k, fmt.Errorf("age-keygen: %w\n%s", err, out)
	}
	recipient := regexp.MustCompile(`age1[0-9a-z]+`).Find(mustRead(identity))
	if recipient == nil {
		return k, errors.New("age-keygen wrote no public key")
	}
	if err := os.WriteFile(k.recipients, append(recipient, '\n'), 0o600); err != nil {
		return k, err
	}
	if out, err := d.flip("accounts", "deletion-ledger", "init", "--ledger", k.ledger); err != nil {
		return k, fmt.Errorf("deletion-ledger init: %w\n%s", err, out)
	}
	unit, err := os.ReadFile(filepath.Join(d.root, "deploy", "systemd", remoteBackupUnit))
	if err != nil {
		return k, err
	}
	if k.priority, err = backupPriority(string(unit), exec.LookPath); err != nil {
		return k, fmt.Errorf("%s: %w", remoteBackupUnit, err)
	}
	return k, nil
}

func (d *deployment) backup() (string, error) {
	out, err := d.prioritized(d.kit.priority, "journal", "backup", "--ledger", d.kit.ledger, "--recipients", d.kit.recipients, "--out", d.kit.out)
	return strings.TrimSpace(out), err
}

// backupPriority is the command prefix that gives a local backup the CPU and
// I/O priority the unit gives the host's. On one vCPU a backup at flip web's
// own priority shares the CPU with it, so without the unit's priority a local
// run would measure an overlap production never sees. Only
// the settings the unit uses are reproduced; any other value is refused
// rather than measured wrongly. macOS has no ionice, so it keeps the CPU
// priority alone; Linux must have ionice to reproduce the unit's idle I/O
// scheduling.
func backupPriority(unit string, lookPath func(string) (string, error)) ([]string, error) {
	return backupPriorityForOS(unit, runtime.GOOS, lookPath)
}

// backupPriorityForOS makes the host-specific ionice rule explicit so its
// Linux and macOS behavior can be tested on either platform.
func backupPriorityForOS(unit, goos string, lookPath func(string) (string, error)) ([]string, error) {
	var prefix []string
	for _, line := range strings.Split(unit, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch key {
		case "Nice":
			n, err := strconv.Atoi(value)
			if err != nil || n < -20 || n > 19 {
				return nil, fmt.Errorf("Nice=%s is not a niceness from -20 to 19", value)
			}
			nice, err := lookPath("nice")
			if err != nil {
				return nil, fmt.Errorf("the unit sets Nice=%s but this host has no nice: %w", value, err)
			}
			prefix = append(prefix, nice, "-n", value)
		case "IOSchedulingClass":
			if value != "idle" {
				return nil, fmt.Errorf("IOSchedulingClass=%s: only idle is reproduced locally", value)
			}
			ionice, err := lookPath("ionice")
			if err != nil {
				if goos != "darwin" {
					return nil, fmt.Errorf("the unit sets IOSchedulingClass=idle but this %s host has no ionice: %w", goos, err)
				}
				continue
			}
			if ionice != "" {
				prefix = append(prefix, ionice, "-c", "3")
			}
		}
	}
	return prefix, nil
}

// flip runs the deployment's own binary from its workdir, so the journal it
// opens is the one being served.
func (d *deployment) flip(args ...string) (string, error) {
	return d.prioritized(nil, args...)
}

// prioritized is flip run through priority, a command prefix such as nice.
func (d *deployment) prioritized(priority []string, args ...string) (string, error) {
	argv := append(append(slices.Clip(priority), d.FlipBin), args...)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = d.Dir
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

// serverLog is the whole server log, which this run's server alone wrote.
func (d *deployment) serverLog() (string, error) {
	return string(mustRead(d.serverLogPath)), nil
}

// scorerCycles are the scorer's, from its output in the same log; the
// harness reads the clock the scorer logged with.
func (d *deployment) scorerCycles() ([]scorerCycle, error) {
	log, err := os.ReadFile(d.serverLogPath)
	if err != nil {
		return nil, err
	}
	return scorerCyclesFromOutput(string(log), time.Local), nil
}

// hostClockOffset is zero because a local deployment and its harness
// read the same machine clock.
func (d *deployment) hostClockOffset() (time.Duration, error) { return 0, nil }

// collectorRuns has nothing to read: no flip-collect.timer runs beside the
// flip web the harness started.
func (d *deployment) collectorRuns() ([]collectorRun, error) {
	return nil, errors.New("the harness started flip web itself, so no flip-collect.timer ran beside it")
}

// unitRestarts has none: the QA launcher runs both processes locally.
func (d *deployment) unitRestarts() ([]unitRestart, error) {
	return nil, nil
}

func isBusy(s string) bool {
	s = strings.ToLower(s)
	return strings.Contains(s, "database is locked") || strings.Contains(s, "sqlite_busy") || strings.Contains(s, "database is busy")
}

func countBusy(log string) int {
	n := 0
	for _, line := range strings.Split(log, "\n") {
		if isBusy(line) {
			n++
		}
	}
	return n
}

// childPID finds the process running name's subcommand whose parent is
// ppid, through ps, which every supported host has. The QA launcher runs
// `flip scorer` beside `flip web`, so the binary's name alone is ambiguous.
func childPID(ppid int, name, subcommand string) (int, error) {
	out, err := exec.Command("ps", "-A", "-o", "pid=,ppid=,args=").Output()
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		pid, _ := strconv.Atoi(f[0])
		parent, _ := strconv.Atoi(f[1])
		if parent == ppid && filepath.Base(f[2]) == name && f[3] == subcommand {
			return pid, nil
		}
	}
	return 0, fmt.Errorf("no %s %s process under %d", name, subcommand, ppid)
}

// readProcess reads one process's resident and swapped memory from
// /proc on Linux. Elsewhere, as on macOS, ps reports only the resident set,
// so swapped memory is unknown rather than zero.
func readProcess(pid int) (processMemory, error) {
	if status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid)); err == nil {
		return parseProcStatus(string(status))
	} else if runtime.GOOS == "linux" {
		return processMemory{}, err
	}
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return processMemory{}, err
	}
	kib, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	return processMemory{KiB: kib, SwapUnknown: true}, err
}

// parseProcStatus takes VmRSS and VmSwap from a Linux /proc/<pid>/status.
// A kernel that omits VmSwap leaves swapped memory unknown.
func parseProcStatus(status string) (processMemory, error) {
	var m processMemory
	var rss, swap bool
	for _, line := range strings.Split(status, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok || (key != "VmRSS" && key != "VmSwap") {
			continue
		}
		f := strings.Fields(value)
		if len(f) != 2 || f[1] != "kB" {
			return processMemory{}, fmt.Errorf("unexpected %s line %q", key, line)
		}
		kib, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil {
			return processMemory{}, fmt.Errorf("unexpected %s line %q: %w", key, line, err)
		}
		if key == "VmRSS" {
			m.KiB, rss = kib, true
		} else {
			m.SwapKiB, swap = kib, true
		}
	}
	if !rss {
		return processMemory{}, errors.New("no VmRSS line in the process status")
	}
	m.SwapUnknown = !swap
	return m, nil
}

func mustRead(path string) []byte {
	b, _ := os.ReadFile(path)
	return b
}

func tail(path string, n int) string {
	lines := strings.Split(strings.TrimRight(string(mustRead(path)), "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}
