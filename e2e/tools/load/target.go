package main

// target.go is where a rehearsal sends its load and what it can observe
// there. The local target is the disposable tools/qa deployment (deploy.go);
// the remote target is a running production-path host, such as
// https://flip.zachjustice.dev, whose own Wiki, journal and configuration
// serve the load. Both sign in as Test Accounts (`flip accounts create-test`),
// so every simulated Account has Paid access, as a paying person's does.
//
// A remote host is observed only through what an operator already has: the
// operator's own administrator sign-in for scheduler timing, and root SSH for
// the host-side measures. No Test Account is ever made an administrator.
// Without either, the measures that need it are reported NOT MEASURED.

import (
	"bytes"
	"cmp"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// credential is one Test Account, as `flip accounts create-test` prints it.
type credential struct {
	UserID   string `json:"user_id"`
	Email    string `json:"email"`
	Password string `json:"password"`
}

type target interface {
	baseURL() string
	// rootCAs is nil for the system roots.
	rootCAs() *x509.CertPool
	// loopbackSources reports whether each Account may speak from its own
	// loopback source address, which only a local server can see.
	loopbackSources() bool
	// describe is the report's deployment line.
	describe() string
	testAccounts(n int) ([]credential, error)
	// administrator signs in an Account holding the administrator role and
	// returns what ends that sign-in; errNoAdministrator says there is none.
	administrator(accounts []*account) (*account, func() error, error)
	// wiki is the fake Wiki the local target serves, nil for a remote one.
	wiki() *shiftedWiki
	// memory reads flip web's and the scorer's resident and swapped memory,
	// failing unless it reads both.
	memory() (rssSample, error)
	// serverLog is the server's log since the run began.
	serverLog() (string, error)
	// scorerCycles are the scorer's cycles since the run began, from its own
	// log, on the host's clock.
	scorerCycles() ([]scorerCycle, error)
	// hostClockOffset is the host clock minus the harness clock,
	// sampled immediately before the load begins. Server log and systemd
	// journal timestamps use the former, while phase boundaries use the
	// latter.
	hostClockOffset() (time.Duration, error)
	// collectorRuns are the host's `flip collect` runs that can overlap the
	// run, on the host's clock.
	collectorRuns() ([]collectorRun, error)
	// unitRestarts are flip-web's and flip-scorer's restarts that can
	// overlap the run, on the host's clock.
	unitRestarts() ([]unitRestart, error)
	backup() (string, error)
	integrity() (string, error)
	host() hostInfo
	stop(keep bool)
}

// The production host's layout (docs/deployment.md, deploy/systemd).
const (
	remoteWorkDir     = "/var/lib/flip"
	remoteJournal     = remoteWorkDir + "/data/journal.db"
	remoteFlip        = "/opt/flip/bin/flip"
	remoteWebUnit     = "flip-web"
	remoteScorerUnit  = "flip-scorer"
	remoteBackupUnit  = "flip-backup.service"
	remoteCollectUnit = "flip-collect.service"
	adminEmailEnv     = "FLIP_LOAD_ADMIN_EMAIL"
	adminPasswordEnv  = "FLIP_LOAD_ADMIN_PASSWORD"
)

// operatorIdx marks the operator's own Account, which is not one of the
// load's Accounts and so has no place among their indexes.
const operatorIdx = -1

// errNeedsSSH refuses a host-side measure on a remote run without -ssh.
var errNeedsSSH = errors.New("needs -ssh to the host as root")

// errNoAdministrator leaves the scheduler unmeasured rather than failing the
// run.
var errNoAdministrator = errors.New("no administrator sign-in")

type remote struct {
	url          string
	accountsFile string
	ssh          *sshHost // nil without -ssh
	// run runs a host command over ssh, or refuses with errNeedsSSH.
	run func(script string) (string, error)
	// started is the host's clock when SSH opened, so reading its log never
	// depends on this machine's clock agreeing with it.
	started int64
}

func newRemote(url, sshDest, accountsFile string) (*remote, error) {
	r := &remote{url: strings.TrimRight(url, "/"), accountsFile: accountsFile,
		run: func(string) (string, error) { return "", errNeedsSSH }}
	if sshDest != "" {
		var err error
		if r.ssh, err = openSSH(sshDest); err != nil {
			return nil, err
		}
		r.run = r.ssh.run
		out, err := r.run("date +%s")
		if err == nil {
			r.started, err = strconv.ParseInt(strings.TrimSpace(out), 10, 64)
		}
		if err != nil {
			r.ssh.close()
			return nil, fmt.Errorf("read the host's clock: %w", err)
		}
	}
	if r.accountsFile == "" && r.ssh == nil {
		return nil, errors.New("a remote run needs -accounts-file or -ssh to provision Test Accounts")
	}
	return r, nil
}

func (r *remote) baseURL() string         { return r.url }
func (r *remote) rootCAs() *x509.CertPool { return nil }
func (r *remote) loopbackSources() bool   { return false }
func (r *remote) wiki() *shiftedWiki      { return nil }
func (r *remote) describe() string {
	return fmt.Sprintf("remote `flip web` at %s with its own Wiki, journal and configuration; latency includes the network round trip", r.url)
}

// testAccounts reads -accounts-file, or provisions over SSH. Provisioning
// rotates every password, so it also retires any credential an earlier run
// left signed in; the output is parsed in memory and never written.
func (r *remote) testAccounts(n int) ([]credential, error) {
	var raw []byte
	if r.accountsFile != "" {
		var err error
		if raw, err = os.ReadFile(r.accountsFile); err != nil {
			return nil, err
		}
	} else {
		out, err := r.run(fmt.Sprintf("cd %s && runuser -u flip -- %s accounts create-test --count %d", remoteWorkDir, remoteFlip, n))
		if err != nil {
			return nil, fmt.Errorf("flip accounts create-test over SSH: %w", err)
		}
		raw = []byte(out)
	}
	return parseCredentials(raw, n)
}

// parseCredentials takes the first n Test Accounts. create-test prints every
// active one, oldest first, so its output can hold more than n, and the oldest
// are the ones earlier runs signed in as.
func parseCredentials(raw []byte, n int) ([]credential, error) {
	var out struct {
		Accounts []credential `json:"accounts"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("read Test Account credentials: %w", err)
	}
	if len(out.Accounts) < n {
		return nil, fmt.Errorf("%d Test Account credentials for %d Accounts; rerun flip accounts create-test --count %d", len(out.Accounts), n, n)
	}
	return out.Accounts[:n], nil
}

// administrator signs in the operator's own Account from the environment.
// Ending it logs out that one Browser session, never the operator's others.
func (r *remote) administrator(accounts []*account) (*account, func() error, error) {
	email, password := os.Getenv(adminEmailEnv), os.Getenv(adminPasswordEnv)
	if email == "" || password == "" {
		return nil, nil, fmt.Errorf("%w: set %s and %s to the operator's own", errNoAdministrator, adminEmailEnv, adminPasswordEnv)
	}
	admin, err := newAccount(operatorIdx, nil, r.url, nil, accounts[0].runID)
	if err != nil {
		return nil, nil, err
	}
	if err := admin.login(credential{Email: email, Password: password}); err != nil {
		return nil, nil, fmt.Errorf("administrator sign-in: %w", err)
	}
	return admin, admin.logout, nil
}

// errUnitRestarting marks a memory read that found a unit with no main
// process while systemd was stopping or starting it. The memory log marks
// that sample missed rather than leaving memory unavailable for the run.
var errUnitRestarting = errors.New("restarting")

// errUnitExited means stat confirmed that the status file vanished, but
// systemd has not yet confirmed a restart. A second read must confirm one
// before the sample can be marked missed.
var errUnitExited = errors.New("process exited")

// memory reads both units' main processes in one round trip, so the two
// readings are one moment's. A unit with no main process (MainPID 0) fails
// the read, as an unreadable status file does; its state and queued jobs say
// whether it is restarting.
func (r *remote) memory() (rssSample, error) {
	// The harness is measured locally: its PID means nothing on the host.
	var ru syscall.Rusage
	harnessOK := syscall.Getrusage(syscall.RUSAGE_SELF, &ru) == nil
	harnessUsec := ru.Utime.Sec*1_000_000 + int64(ru.Utime.Usec) + ru.Stime.Sec*1_000_000 + int64(ru.Stime.Usec)
	out, err := r.run(fmt.Sprintf(`for unit in %s %s; do
  pid=$(systemctl show -p MainPID --value "$unit") || exit 1
  if [ "$pid" = 0 ]; then
    echo "== $unit down $(systemctl show -p ActiveState --value "$unit") $(systemctl list-jobs --no-legend "$unit.service" | wc -l)"
    continue
  fi
  echo "== $unit"
  if ! cat "/proc/$pid/status"; then
    exited=0
    if ! stat_error=$(LC_ALL=C stat "/proc/$pid/status" 2>&1); then
      case "$stat_error" in
        *": No such file or directory") exited=1 ;;
        *) printf '%%s\n' "$stat_error" >&2 ;;
      esac
    fi
    if [ "$exited" -eq 0 ]; then
      echo "$unit has no readable main process" >&2
      exit 1
    fi
    latest=$(systemctl show -p MainPID --value "$unit") || exit 1
    state=$(systemctl show -p ActiveState --value "$unit") || exit 1
    jobs=$(systemctl list-jobs --no-legend "$unit.service" | wc -l)
    if { [ "$latest" != 0 ] && [ "$latest" != "$pid" ]; } || [ "$state" = activating ] || [ "$state" = deactivating ] || [ "$jobs" -ne 0 ]; then
      echo "== $unit down $state $jobs restart"
      continue
    fi
    echo "== $unit down $state $jobs exited"
    continue
  fi
done
# CPU is diagnostic: a missing counter must never fail a memory read.
for unit in %s %s; do
  group=$(systemctl show -p ControlGroup --value "$unit" 2>/dev/null)
  invocation=$(systemctl show -p InvocationID --value "$unit" 2>/dev/null)
  if [ -n "$group" ] && [ -n "$invocation" ]; then
    echo "== cpu $unit $invocation"
    cat "/sys/fs/cgroup$group/cpu.stat" 2>/dev/null || true
  fi
done
echo '== cpu uptime'
cut -d' ' -f1 /proc/uptime 2>/dev/null || true
echo '== cpu host'
sed -n '1p' /proc/stat 2>/dev/null || true`, remoteWebUnit, remoteScorerUnit, remoteWebUnit, remoteScorerUnit))
	if err != nil {
		return rssSample{}, err
	}
	m, err := parseUnitStatuses(out)
	if err == nil {
		m.CPU = parseCPUSample(out)
		if harnessOK {
			if m.CPU == nil {
				m.CPU = &cpuSample{}
			}
			m.CPU.Harness = cpuCounter{Usec: harnessUsec, Valid: true}
		}
	}
	return m, err
}

// parseUnitStatuses reads the "== <unit>" sections memory prints, each
// followed by that unit's /proc/<pid>/status, and requires both units. A
// "== <unit> down <ActiveState> <jobs>" header is a unit with no main
// process. A trailing "restart" means its status file disappeared and a
// second systemd check confirmed a transition. A trailing "exited" means the
// status file vanished without that confirmation; a retry may supply it.
// Any other failure outranks a restart, which costs one sample.
func parseUnitStatuses(out string) (rssSample, error) {
	sections, down := map[string]string{}, map[string][]string{}
	unit := ""
	for _, line := range strings.Split(out, "\n") {
		if header, ok := strings.CutPrefix(line, "== "); ok {
			f := strings.Fields(header)
			if len(f) == 0 {
				unit = ""
				continue
			}
			unit = f[0]
			if (len(f) == 4 || len(f) == 5 && (f[4] == "restart" || f[4] == "exited")) && f[1] == "down" {
				down[unit], unit = f[2:], ""
				continue
			}
			sections[unit] = ""
			continue
		}
		if unit != "" {
			sections[unit] += line + "\n"
		}
	}
	var both [2]processMemory
	var restarting error
	var exited error
	for i, name := range []string{remoteWebUnit, remoteScorerUnit} {
		if d, ok := down[name]; ok {
			state, jobs := d[0], d[1]
			if len(d) == 3 && d[2] == "exited" {
				exited = cmp.Or(exited, fmt.Errorf("%s status disappeared before systemd saw a restart: %w (%s, %s job(s) queued)", name, errUnitExited, state, jobs))
				continue
			}
			if state != "activating" && state != "deactivating" && jobs == "0" && len(d) != 3 {
				return rssSample{}, fmt.Errorf("%s has no main process (%s)", name, state)
			}
			if len(d) == 3 {
				restarting = cmp.Or(restarting, fmt.Errorf("%s status disappeared during restart: %w (%s, %s job(s) queued)", name, errUnitRestarting, state, jobs))
			} else {
				restarting = cmp.Or(restarting, fmt.Errorf("%s has no main process: %w (%s, %s job(s) queued)", name, errUnitRestarting, state, jobs))
			}
			continue
		}
		status, ok := sections[name]
		if !ok {
			return rssSample{}, fmt.Errorf("no memory read for %s", name)
		}
		m, err := parseProcStatus(status)
		if err != nil {
			return rssSample{}, fmt.Errorf("%s: %w", name, err)
		}
		both[i] = m
	}
	if exited != nil {
		return rssSample{}, exited
	}
	if restarting != nil {
		return rssSample{}, restarting
	}
	return bothProcesses(both[0], both[1]), nil
}

func (r *remote) serverLog() (string, error) {
	return r.run(fmt.Sprintf("journalctl -u %s --since @%d -o cat --no-pager", remoteWebUnit, r.started))
}

// scorerCycles reads the scorer unit's journal over the same connection as
// flip web's log.
func (r *remote) scorerCycles() ([]scorerCycle, error) {
	out, err := r.run(scorerJournal(r.started))
	if err != nil {
		return nil, err
	}
	return scorerCyclesFromJournal(out)
}

// hostClockOffset samples the host time over the same SSH connection
// used to read its log. The host's answer occurred somewhere in the command's
// round trip, so the harness midpoint is the least biased local comparison.
func (r *remote) hostClockOffset() (time.Duration, error) {
	before := time.Now()
	out, err := r.run("date +%s%N")
	after := time.Now()
	if err != nil {
		return 0, fmt.Errorf("read the host's clock near load start: %w", err)
	}
	nanos, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse the host's clock near load start: %w", err)
	}
	midpoint := before.Add(after.Sub(before) / 2)
	return time.Duration(nanos - midpoint.UnixNano()), nil
}

// collectorRuns reads the collector unit's runs from the host's journal over
// the same connection as the server log. A run can still be active when SSH
// opens, so retain its start job for the collector's whole timeout.
func (r *remote) collectorRuns() ([]collectorRun, error) {
	out, err := r.run(collectorJournal(r.started - int64(collectorTimeout/time.Second)))
	if err != nil {
		return nil, err
	}
	return collectorRunsFrom(out)
}

// unitRestarts reads both units' stops and starts from the host's journal
// over the same connection as the server log.
func (r *remote) unitRestarts() ([]unitRestart, error) {
	out, err := r.run(restartJournal(r.started - int64(restartLookback/time.Second)))
	if err != nil {
		return nil, err
	}
	return unitRestartsFrom(out)
}

// backup runs the host's own scheduled backup unit, so the overlap measured
// is a real published backup. systemctl waits for the oneshot to finish and
// fails when it does; its invocation id selects that run's lines alone.
func (r *remote) backup() (string, error) {
	out, err := r.run(fmt.Sprintf(`systemctl start %[1]s && journalctl -o cat --no-pager _SYSTEMD_INVOCATION_ID="$(systemctl show -p InvocationID --value %[1]s)"`, remoteBackupUnit))
	if err != nil {
		return "", err
	}
	return backupLine(out)
}

// backupLine is the summary `flip journal backup` logs once it publishes;
// without one, the unit did not run a backup.
func backupLine(log string) (string, error) {
	line := ""
	for _, l := range strings.Split(log, "\n") {
		if strings.HasPrefix(l, "journal backup ") {
			line = l
		}
	}
	if line == "" {
		return "", fmt.Errorf("%s logged no journal backup line", remoteBackupUnit)
	}
	return line, nil
}

func (r *remote) integrity() (string, error) {
	out, err := r.run(fmt.Sprintf("sqlite3 -readonly %s 'PRAGMA integrity_check'", remoteJournal))
	return strings.Join(strings.Split(strings.TrimSpace(out), "\n"), "; "), err
}

func (r *remote) host() hostInfo { return describeHost(r.run, filepath.Dir(remoteJournal)) }

func (r *remote) stop(bool) {
	if r.ssh != nil {
		r.ssh.close()
	}
}

// sshHost multiplexes every command over one root SSH connection. The
// control socket lives under /tmp because a socket path must fit in about
// 100 bytes, which macOS's per-user temporary directory leaves no room for.
type sshHost struct {
	dest, dir string
}

func openSSH(dest string) (*sshHost, error) {
	dir, err := os.MkdirTemp("/tmp", "flip-load-ssh-")
	if err != nil {
		return nil, err
	}
	s := &sshHost{dest: dest, dir: dir}
	if _, err := s.run("true"); err != nil {
		s.close()
		return nil, fmt.Errorf("ssh %s: %w", dest, err)
	}
	return s, nil
}

func (s *sshHost) args(extra ...string) []string {
	// The keepalives end a stalled connection, which would otherwise hold a
	// monitor, and so the whole run, forever.
	return append([]string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=10", "-o", "ServerAliveCountMax=3", "-o", "ControlMaster=auto",
		"-o", "ControlPath=" + filepath.Join(s.dir, "control"), "-o", "ControlPersist=10m"}, extra...)
}

func (s *sshHost) run(script string) (string, error) {
	cmd := exec.Command("ssh", s.args(s.dest, script)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func (s *sshHost) close() {
	_ = exec.Command("ssh", s.args("-O", "exit", s.dest)...).Run()
	_ = os.RemoveAll(s.dir)
}
