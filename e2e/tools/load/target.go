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
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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
	residentKiB() (int64, error)
	// busyLines counts the server's log lines since the run began that
	// surface SQLite contention.
	busyLines() (int, error)
	backup() (string, error)
	integrity() (string, error)
	host() hostInfo
	stop(keep bool)
}

// The production host's layout (docs/deployment.md, deploy/systemd).
const (
	remoteWorkDir    = "/var/lib/flip"
	remoteJournal    = remoteWorkDir + "/data/journal.db"
	remoteFlip       = "/opt/flip/bin/flip"
	remoteWebUnit    = "flip-web"
	remoteBackupUnit = "flip-backup.service"
	adminEmailEnv    = "FLIP_LOAD_ADMIN_EMAIL"
	adminPasswordEnv = "FLIP_LOAD_ADMIN_PASSWORD"
)

// errNeedsSSH refuses a host-side measure on a remote run without -ssh.
var errNeedsSSH = errors.New("needs -ssh to the host as root")

// errNoAdministrator leaves the scheduler unmeasured rather than failing the
// run.
var errNoAdministrator = errors.New("no administrator sign-in")

type remote struct {
	url          string
	accountsFile string
	ssh          *sshHost // nil without -ssh
	// started is the host's clock when SSH opened, so reading its log never
	// depends on this machine's clock agreeing with it.
	started int64
}

func newRemote(url, sshDest, accountsFile string) (*remote, error) {
	r := &remote{url: strings.TrimRight(url, "/"), accountsFile: accountsFile}
	if sshDest != "" {
		var err error
		if r.ssh, err = openSSH(sshDest); err != nil {
			return nil, err
		}
		out, err := r.ssh.run("date +%s")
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
		out, err := r.ssh.run(fmt.Sprintf("cd %s && runuser -u flip -- %s accounts create-test --count %d", remoteWorkDir, remoteFlip, n))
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
	admin, err := newAccount(-1, nil, r.url, nil, accounts[0].run)
	if err != nil {
		return nil, nil, err
	}
	if err := admin.login(credential{Email: email, Password: password}); err != nil {
		return nil, nil, fmt.Errorf("administrator sign-in: %w", err)
	}
	return admin, admin.logout, nil
}

func (r *remote) residentKiB() (int64, error) {
	if r.ssh == nil {
		return 0, errNeedsSSH
	}
	out, err := r.ssh.run(fmt.Sprintf(`ps -o rss= -p "$(systemctl show -p MainPID --value %s)"`, remoteWebUnit))
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(out), 10, 64)
}

func (r *remote) busyLines() (int, error) {
	if r.ssh == nil {
		return 0, errNeedsSSH
	}
	out, err := r.ssh.run(fmt.Sprintf("journalctl -u %s --since @%d -o cat --no-pager", remoteWebUnit, r.started))
	if err != nil {
		return 0, err
	}
	return countBusy(out), nil
}

// backup runs the host's own scheduled backup unit, so the overlap measured
// is a real published backup. systemctl waits for the oneshot to finish and
// fails when it does; its invocation id selects that run's lines alone.
func (r *remote) backup() (string, error) {
	if r.ssh == nil {
		return "", errNeedsSSH
	}
	out, err := r.ssh.run(fmt.Sprintf(`systemctl start %[1]s && journalctl -o cat --no-pager _SYSTEMD_INVOCATION_ID="$(systemctl show -p InvocationID --value %[1]s)"`, remoteBackupUnit))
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
	if r.ssh == nil {
		return "", errNeedsSSH
	}
	out, err := r.ssh.run(fmt.Sprintf("sqlite3 -readonly %s 'PRAGMA integrity_check'", remoteJournal))
	return strings.Join(strings.Split(strings.TrimSpace(out), "\n"), "; "), err
}

func (r *remote) host() hostInfo {
	if r.ssh == nil {
		return describeHost(func(string) (string, error) { return "", errNeedsSSH }, "")
	}
	return describeHost(r.ssh.run, filepath.Dir(remoteJournal))
}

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

func countBusy(log string) int {
	n := 0
	for _, line := range strings.Split(log, "\n") {
		if isBusy(line) {
			n++
		}
	}
	return n
}
