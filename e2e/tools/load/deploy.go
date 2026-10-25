package main

// deploy.go stands up the disposable deployment under load: the QA
// launcher's compiled HTTPS `flip web` (tools/qa -json, so the server is
// configured exactly as for manual QA, with its mail capture), pointed at
// the shifted fake Wiki, in a workdir this tool creates and removes.

import (
	"bufio"
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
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
	Event       string   `json:"event"`
	BaseURL     string   `json:"base_url"`
	CertFile    string   `json:"cert_file"`
	Dir         string   `json:"dir"`
	JournalPath string   `json:"journal_path"`
	FlipBin     string   `json:"flip_bin"`
	To          []string `json:"to"`
	Links       []string `json:"links"`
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
	Wiki        *shiftedWiki
	TickSeconds int

	qa        *exec.Cmd
	serverLog string
	exited    chan struct{}

	mu   sync.Mutex
	mail []qaEvent
}

type deployOptions struct {
	Root        string
	FlipBin     string
	TickSeconds int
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
	if d.Wiki, err = startShiftedWiki(filepath.Join(opts.Root, "e2e", "testdata", "wiki")); err != nil {
		return nil, fmt.Errorf("start the fake Wiki: %w", err)
	}
	deployDir := filepath.Join(d.work, "deploy")
	if err := os.MkdirAll(deployDir, 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(deployDir, "config.yaml"), []byte(deployConfig), 0o600); err != nil {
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
	d.serverLog = filepath.Join(d.work, "server.log")
	logFile, err := os.Create(d.serverLog)
	if err != nil {
		return nil, err
	}
	d.qa.Stderr = logFile
	fmt.Fprintf(opts.Log, "starting the QA deployment (server output: %s)\n", d.serverLog)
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
			if json.Unmarshal(scanner.Bytes(), &ev) != nil {
				continue
			}
			switch ev.Event {
			case "ready":
				ready <- ev
			case "mail":
				d.mu.Lock()
				d.mail = append(d.mail, ev)
				d.mu.Unlock()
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
	case <-d.exited:
		return nil, fmt.Errorf("the QA launcher exited before it was ready:\n%s", tail(d.serverLog, 40))
	case <-time.After(5 * time.Minute):
		return nil, errors.New("the QA launcher was not ready after 5 minutes")
	}
	d.ServerPID, _ = childPID(d.qa.Process.Pid, filepath.Base(d.FlipBin))
	ok = true
	return d, nil
}

// waitForLink returns the first link mailed to email.
func (d *deployment) waitForLink(email string, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		d.mu.Lock()
		for _, m := range d.mail {
			if len(m.To) == 1 && m.To[0] == email && len(m.Links) > 0 {
				d.mu.Unlock()
				return m.Links[0], nil
			}
		}
		d.mu.Unlock()
		select {
		case <-d.exited:
			return "", errors.New("the deployment exited")
		case <-time.After(100 * time.Millisecond):
		}
	}
	return "", fmt.Errorf("no mail reached %s within %s", email, timeout)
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

// grantAdministrator gives the Account the administrator role in the
// disposable journal, the host-side step docs/account-administration.md
// describes; there is no route for it.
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
type backupKit struct{ ledger, recipients, out string }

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
	return k, nil
}

func (d *deployment) backup(k backupKit) (string, error) {
	out, err := d.flip("journal", "backup", "--ledger", k.ledger, "--recipients", k.recipients, "--out", k.out)
	return strings.TrimSpace(out), err
}

// flip runs the deployment's own binary from its workdir, so the journal it
// opens is the one being served.
func (d *deployment) flip(args ...string) (string, error) {
	cmd := exec.Command(d.FlipBin, args...)
	cmd.Dir = d.Dir
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

// busyLines counts server log lines that surface SQLite contention.
func (d *deployment) busyLines() int {
	n := 0
	for _, line := range strings.Split(string(mustRead(d.serverLog)), "\n") {
		if isBusy(line) {
			n++
		}
	}
	return n
}

func isBusy(s string) bool {
	s = strings.ToLower(s)
	return strings.Contains(s, "database is locked") || strings.Contains(s, "sqlite_busy") || strings.Contains(s, "database is busy")
}

// childPID finds the process named name whose parent is ppid, through ps,
// which every supported host has.
func childPID(ppid int, name string) (int, error) {
	out, err := exec.Command("ps", "-A", "-o", "pid=,ppid=,comm=").Output()
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		pid, _ := strconv.Atoi(f[0])
		parent, _ := strconv.Atoi(f[1])
		if parent == ppid && filepath.Base(f[2]) == name {
			return pid, nil
		}
	}
	return 0, fmt.Errorf("no %s process under %d", name, ppid)
}

// residentKiB reads one process's resident set size.
func residentKiB(pid int) (int64, error) {
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
}

func mustRead(path string) []byte {
	b, _ := os.ReadFile(path)
	return b
}

func tail(path string, n int) string {
	lines := strings.Split(strings.TrimRight(string(mustRead(path)), "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}
