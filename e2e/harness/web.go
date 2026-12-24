package harness

// web.go extends the harness with a real HTTPS front for `flip web`:
// generating a throwaway TLS certificate, resolving a free loopback port,
// starting the compiled binary as a background process with a complete
// FLIP_WEB_* environment beside the `flip scorer` it reads generations from,
// and handing the test a cookie-jar-carrying *http.Client to drive it with
// arbitrary methods, headers and redirect control.
//
// RunRawEnv (cli.go) already covers the FAIL-CLOSED half of `flip web`'s
// contract -- run it to completion with an incomplete/malformed FLIP_WEB_*
// environment and inspect its exit code/stderr/created files, exactly like
// every other black-box invocation in this harness. This file is only for
// the POSITIVE half: a complete, valid configuration that actually binds a
// listener and must be driven with a real TLS client, not a one-shot
// Run/RunRaw.

import (
	"bytes"
	"crypto/tls"
	"encoding/hex"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness/hermetic"
)

// WebProcess is a `flip web` instance started with a valid deployment
// configuration and (per StartWeb's readiness wait) already accepting
// connections.
//
// Process supervision itself -- starting, waiting for readiness, and the
// SIGINT-then-Kill shutdown -- is hermetic.WebProcess, shared with the manual
// QA launcher (see that package's doc comment). This type adds what only a
// test wants: a driving client, t.Cleanup-scoped shutdown, and output with
// ANSI escapes stripped.
type WebProcess struct {
	*hermetic.WebProcess

	// BaseURL is this instance's canonical origin, e.g.
	// "https://127.0.0.1:54321" -- also FLIP_WEB_ORIGIN's value, so a test
	// can build any path against it directly.
	BaseURL string
	// Client trusts this instance's throwaway self-signed certificate and
	// carries a cookie jar (net/http/cookiejar), so a sequence of requests
	// -- e.g. GET /api/auth/csrf then a cookie-bearing follow-up -- behaves
	// like a real browser's. Redirects are NOT followed automatically
	// (CheckRedirect returns http.ErrUseLastResponse), so a test can
	// inspect a 3xx response directly rather than only its final
	// destination.
	Client *http.Client
	// Scorer is the `flip scorer` StartWeb started beside this server, under
	// the same environment and in the same workdir, so both find generations
	// in GenerationDir. It is nil for a server started alone
	// (StartWebAloneAt). Stop stops it too.
	Scorer *ScorerProcess

	t    *testing.T
	w    *Workdir
	addr string
	env  map[string]string
}

// ValidWebEnv returns a complete, valid FLIP_WEB_* environment for
// dir/addr: a fresh self-signed certificate, an origin matching addr
// exactly, fixed 32-byte keys, and the refresh recovery key file
// (WriteRecoveryKeyFile) beside the certificate, outside the journal's data
// directory. Callers layer overrides on top (env param to StartWeb/RunRawEnv)
// to break exactly one setting.
func ValidWebEnv(t *testing.T, dir, addr string) map[string]string {
	t.Helper()
	certFile, keyFile := WriteSelfSignedCert(t, dir, "127.0.0.1")
	return map[string]string{
		"FLIP_WEB_REFRESH_RECOVERY_KEY_FILE": WriteRecoveryKeyFile(t, dir, RecoveryKeyLine(1, 0x33)),
		"FLIP_WEB_ADDR":                      addr,
		"FLIP_WEB_ORIGIN":                    "https://" + addr,
		"FLIP_WEB_TLS_CERT_FILE":             certFile,
		"FLIP_WEB_TLS_KEY_FILE":              keyFile,
		"FLIP_WEB_COOKIE_HASH_KEY":           hex.EncodeToString(bytes.Repeat([]byte{0x11}, 32)),
		"FLIP_WEB_CSRF_KEY":                  hex.EncodeToString(bytes.Repeat([]byte{0x22}, 32)),
		"FLIP_WEB_TRUSTED_PROXIES":           "none",
		"FLIP_WEB_LOCAL_USER_ID":             "",
		// A developer's own reporting destination must never receive a
		// test's failures; a test that wants reporting names a fake provider.
		"FLIP_ERROR_REPORTING_DSN":         "",
		"FLIP_ERROR_REPORTING_ENVIRONMENT": "",
		"FLIP_ERROR_REPORTING_CA_FILE":     "",
	}
}

// RecoveryKeyLine is one "<version> <hex key>" line of a refresh recovery
// key file, with every key byte set to fill. The same version and fill give
// the same key, so a workdir's restarted server can still open what an
// earlier process sealed.
func RecoveryKeyLine(version int, fill byte) string {
	return strconv.Itoa(version) + " " + hex.EncodeToString(bytes.Repeat([]byte{fill}, 32)) + "\n"
}

// WriteRecoveryKeyFile (re)writes dir/recovery.keys privately with body and
// returns its path: FLIP_WEB_REFRESH_RECOVERY_KEY_FILE. A test rotates keys
// or makes them unavailable by rewriting or removing it under a running
// server, which rereads it on every refresh.
func WriteRecoveryKeyFile(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "recovery.keys")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write recovery key file: %v", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatalf("chmod recovery key file: %v", err)
	}
	return path
}

// OfflineAPIBase is the market API StartWeb points `flip web` and its scorer
// at unless a test names its own FLIP_API_BASE: a closed local port. The
// scorer fetches market data from its first moment, and a test that is not
// about Recommendations must neither reach the real Wiki API nor wait on it
// -- its cycles simply fail, and POST /api/recommendations answers 503. A
// test that wants Market Snapshots passes a FakeWiki's BaseURL.
const OfflineAPIBase = "http://127.0.0.1:1"

// StartWeb starts `flip scorer` and then `flip web` in the background, the
// two processes a deployment runs, both under a valid deployment
// configuration (a fresh self-signed certificate and a free loopback port).
// It applies env on top of that default for both (so a test can name its own
// FLIP_WEB_TRUSTED_PROXIES, or override the origin to test a mismatch
// against its OWN claimed origin while the server still binds under the
// real one -- see cli_web_test.go), and blocks until the server answers
// GET /api/tax-config or the process exits, whichever comes first. It
// fails the test outright if the server never becomes reachable; a test
// about a configuration that should fail closed belongs on RunRawEnv
// instead (see this file's package doc comment), not here.
//
// The processes and the journal.db (if any -- the server opens one only on
// the first request that needs it) are cleaned up automatically.
func (w *Workdir) StartWeb(t *testing.T, env map[string]string) *WebProcess {
	t.Helper()
	return w.StartWebAt(t, FreeLoopbackAddr(t), env)
}

// StartWebAt restarts a compiled server, and a scorer beside it, on the same
// loopback origin, so a Plugin's origin-bound private connection survives
// the process restart.
func (w *Workdir) StartWebAt(t *testing.T, addr string, env map[string]string) *WebProcess {
	t.Helper()
	return w.startWeb(t, addr, env, true)
}

// StartWebAloneAt starts `flip web` with no scorer beside it: it installs
// whatever generations already are, or later appear, in its generation
// directory, and nothing else publishes one.
func (w *Workdir) StartWebAloneAt(t *testing.T, addr string, env map[string]string) *WebProcess {
	t.Helper()
	return w.startWeb(t, addr, env, false)
}

// Restart stops this `flip web` alone the way `systemctl restart` does --
// SIGTERM, then wait for it to answer what it accepted and exit -- and starts
// another on the same address under the same environment. The scorer keeps
// running, untouched, and now belongs to the new server: a test sees what a
// restarted server serves before the scorer's next cycle.
func (p *WebProcess) Restart(t *testing.T) *WebProcess {
	return p.RestartDuring(t, func() {})
}

// RestartDuring runs stopped after the old listener has exited and before starting its replacement.
func (p *WebProcess) RestartDuring(t *testing.T, stopped func()) *WebProcess {
	t.Helper()
	if err := p.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.Exited():
	case <-time.After(restartStopTimeout):
		p.WebProcess.Stop()
		t.Fatalf("flip web did not exit within %s of SIGTERM:\n%s", restartStopTimeout, p.Output())
	}
	stopped()
	next := p.w.startWeb(t, p.addr, p.env, false)
	next.Scorer, p.Scorer = p.Scorer, nil
	return next
}

// restartStopTimeout is flip-web.service's TimeoutStopSec, after which
// systemd would kill the process.
const restartStopTimeout = 35 * time.Second

func (w *Workdir) startWeb(t *testing.T, addr string, env map[string]string, withScorer bool) *WebProcess {
	t.Helper()
	full := ValidWebEnv(t, w.Dir, addr)
	for k, v := range env {
		full[k] = v
	}
	// The origin a test wants to OBSERVE (BaseURL, what the client
	// connects to) is always the real bind address; FLIP_WEB_ORIGIN itself
	// may have been deliberately overridden above to something else, e.g.
	// to prove a canonical-origin mismatch is rejected even though the
	// server is genuinely listening on addr.
	baseURL := "https://" + addr

	cmdEnv := w.Env(OfflineAPIBase, 0)
	for k, v := range full {
		cmdEnv = replaceEnv(cmdEnv, k, v)
	}
	// The scorer needs none of the FLIP_WEB_* settings, but receiving them
	// keeps one environment the whole truth about both processes: the same
	// market, clock, interval and generation directory.
	var scorer *ScorerProcess
	if withScorer {
		scorer = w.startScorer(t, cmdEnv)
	}
	client := &http.Client{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("new cookie jar: %v", err)
	}
	client.Jar = jar

	probe, err := newWebReadiness(baseURL, full["FLIP_WEB_ORIGIN"], full["FLIP_WEB_TLS_CERT_FILE"])
	if err != nil {
		t.Fatal(err)
	}
	bin := flipBin()
	proc, err := hermetic.StartWeb(hermetic.WebOptions{
		Argv:  append(append([]string{}, bin...), "web"),
		Dir:   w.Dir,
		Env:   cmdEnv,
		Ready: probe.check,
	})
	if err != nil {
		// A test about a configuration that should fail closed belongs on
		// RunRawEnv, so anything that fails here is a broken test setup.
		t.Fatal(err)
	}
	t.Logf("web ready: child_pid=%d responder_certificate_sha256=%x %s", proc.PID(), probe.certificate, probe)
	t.Cleanup(func() {
		if t.Failed() {
			select {
			case <-proc.Exited():
				t.Logf("web child_pid=%d exit: %v", proc.PID(), proc.ExitErr())
			default:
				t.Logf("web child_pid=%d still running before cleanup", proc.PID())
			}
		}
		proc.Stop()
	})
	return &WebProcess{WebProcess: proc, BaseURL: baseURL, Client: client, Scorer: scorer,
		t: t, w: w, addr: addr, env: env}
}

// Stop stops `flip web` and then the scorer beside it, if any. It stays safe
// to call more than once, so a test that stops a process early -- e.g. to
// start a SECOND instance over the same journal.db in a restart/durability
// test -- does not need to skip the t.Cleanup StartWeb registered.
func (p *WebProcess) Stop() {
	p.WebProcess.Stop()
	if p.Scorer != nil {
		p.Scorer.Stop()
	}
}

// PID, for OS-process-listing assertions, is the embedded
// hermetic.WebProcess's: the `flip web` process, never the scorer.

// Stdout/Stderr return everything the process has printed so far, with ANSI
// escapes stripped -- useful for asserting "Serving on" appeared, or
// inspecting a startup failure's message. They shadow the embedded raw
// versions for the reason Result.Stdout strips too (see cli.go): an assertion
// should read what a human reads.
func (p *WebProcess) Stdout() string { return StripANSI(p.WebProcess.Stdout()) }
func (p *WebProcess) Stderr() string { return StripANSI(p.WebProcess.Stderr()) }

// WriteSelfSignedCert writes a throwaway self-signed ECDSA certificate/key
// pair for host into dir, returning both file paths.
func WriteSelfSignedCert(t *testing.T, dir, host string) (certFile, keyFile string) {
	t.Helper()
	certFile, keyFile, err := hermetic.WriteSelfSignedCert(dir, host)
	if err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}
