package main

// session.go stands up one isolated QA deployment and tears it down again.
//
// The tool exists because manual QA of the Account lifecycle had no honest
// way to run: the compiled server's verification, password-reset and
// email-change routes only work with a real SMTP relay, so a person either
// configured one (slow, and it mails real addresses) or tested the frontend
// against mocked API responses -- which cannot prove the link in a message is
// the link the server built. Here the same capture server the e2e suite uses
// (harness/hermetic) receives the real message over real authenticated TLS
// SMTP, and the launcher prints the link it carried.
//
// Two decisions keep it from becoming a second, weaker server mode:
//
//   - It configures nothing the production path does not. The binary is the
//     compiled `flip web`, beside the `flip scorer` whose generations it
//     serves, exactly the two processes production runs; the certificate is
//     a real one, the FLIP_WEB_*
//     environment is complete and validated by the binary itself, and
//     FLIP_WEB_LOCAL_USER_ID, a retired setting the binary refuses, is
//     explicitly cleared so an inherited value cannot fail the QA run.
//   - It owns a disposable journal. The server runs with its working
//     directory inside a throwaway workdir, so `data/journal.db` resolves
//     there and the operator's real record is never opened, let alone
//     written.

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/zachjustice/osrs-trader/e2e/harness/hermetic"
)

// options is what a caller may choose about a QA session. Every zero value
// is a working default, so the launcher's flags are thin and its test passes
// almost nothing.
type options struct {
	// Addr is the loopback "host:port" the server binds, whose host must be
	// a numeric address (it goes into the certificate's SAN). Empty means a
	// free ephemeral port on 127.0.0.1 -- which is what the test wants, and
	// what a second concurrent launcher wants; the CLI's own default is a
	// fixed port instead, so an operator's browser keeps one certificate
	// exception across runs.
	Addr string
	// Dir is the workdir holding the disposable journal, the certificates and
	// nothing else. Empty means a fresh temp directory, which close() removes;
	// a directory the caller named is never removed, and one that already
	// holds a journal is refused outright.
	Dir string
	// FlipBin is a prebuilt `flip` binary. Empty means FLIP_BIN, and failing
	// that a build of <root>/bin/flip -- which is also the only location from
	// which the server resolves <root>/web/dist.
	FlipBin string
	// RepoRoot is the repository to build from. Empty means walk up from the
	// working directory.
	RepoRoot string
	// BuildWeb rebuilds web/dist even when it is already present.
	BuildWeb      bool
	FakeStripeBin string
	ClockFile     string
	// KeepDir leaves the workdir on disk after close(), for inspecting the
	// journal afterwards.
	KeepDir bool
	// Log receives progress about building and starting. nil discards it.
	Log io.Writer
}

// session is one running QA deployment.
type session struct {
	// BaseURL is the deployment's canonical origin, and also FLIP_MAIL_ORIGIN:
	// every link in a captured message points back here, which is what makes
	// a captured link clickable.
	BaseURL string
	// Dir, JournalPath, CertFile, KeyFile and RecoveryKeyFile are the
	// disposable state. RecoveryKeyFile is the refresh recovery key, a
	// private file beside the certificate and outside the journal directory.
	Dir             string
	JournalPath     string
	CertFile        string
	KeyFile         string
	RecoveryKeyFile string
	// FlipBin and WebDist are what is actually being tested.
	FlipBin       string
	WebDist       string
	FakeStripeURL string
	clockFile     string
	fakeStripe    *exec.Cmd
	// Mail is the capture server the process delivers to.
	Mail *hermetic.MailServer
	// Plugin is this session's loopback PKCE authorization request.
	Plugin pluginRequest

	// cookieHashKey and csrfKey are freshly generated per session and must
	// never be printed; they are held only so a test can assert that.
	cookieHashKey string
	csrfKey       string

	// proc is the running server and scorer the `flip scorer` beside it,
	// started first in the same workdir and environment, so both find
	// generations in its data/generations. Everything about supervising them
	// -- start, readiness, the SIGINT-then-Kill stop -- is hermetic's, shared
	// with the e2e harness.
	proc   *hermetic.WebProcess
	scorer *hermetic.WebProcess
	// serverOut is both processes' streams interleaved in arrival order,
	// which is what follow() tails: for QA reading, "when did it say this"
	// matters and "which stream" does not.
	serverOut *hermetic.LockedBuffer

	removeDir bool

	closeOnce sync.Once
}

// startSession builds what it needs, starts the capture server and the
// compiled `flip web` process, and returns once the deployment answers. It
// cleans up everything it created on any failure, so a caller only has to
// call close() on success.
func startSession(opts options) (*session, error) {
	return startSessionWithPort(opts, freePortOn)
}

func startSessionWithPort(opts options, portOn func(string) (string, error)) (*session, error) {
	_, requestedPort, parseErr := net.SplitHostPort(opts.Addr)
	autoPort := opts.Addr == "" || (parseErr == nil && requestedPort == "0")
	const maxAttempts = 4
	// Another launcher can take an ephemeral port after it is selected but
	// before flip web binds it. A fresh workdir lets the whole attempt retry.
	for attempt := 1; ; attempt++ {
		s, err := startSessionOnce(opts, portOn)
		if err == nil || !autoPort || opts.Dir != "" ||
			!strings.Contains(err.Error(), "bind: address already in use") || attempt >= maxAttempts {
			return s, err
		}
	}
}

func startSessionOnce(opts options, portOn func(string) (string, error)) (*session, error) {
	log := opts.Log
	if log == nil {
		log = io.Discard
	}

	// The repository root and the binary are both resolved to absolute paths
	// before anything else: ensureWebDist compares two derived paths for
	// equality, and the server process runs with its working directory
	// somewhere else entirely.
	root := opts.RepoRoot
	if root == "" {
		var err error
		if root, err = findRepoRoot(); err != nil {
			return nil, err
		}
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve the repository root: %w", err)
	}
	if opts.ClockFile != "" {
		if !filepath.IsAbs(opts.ClockFile) {
			return nil, fmt.Errorf("clock file must be absolute")
		}
		if _, err := os.Stat(opts.ClockFile); err != nil {
			return nil, fmt.Errorf("read clock file: %w", err)
		}
	}
	bin := opts.FlipBin
	if bin == "" {
		// FLIP_BIN is this module's documented way to name a prebuilt binary
		// (e2e/README.md), and honoring it is what keeps `cd e2e && go test
		// ./...` -- which runs this package's own tests, in CI too -- from
		// rebuilding over the binary the caller just built.
		if bin, err = flipBinFromEnv(); err != nil {
			return nil, err
		}
	}
	if bin == "" {
		if bin, err = buildFlip(root, log); err != nil {
			return nil, err
		}
	}
	if bin, err = filepath.Abs(bin); err != nil {
		return nil, fmt.Errorf("resolve the flip binary path: %w", err)
	}
	webDist, err := ensureWebDist(root, bin, opts.BuildWeb, log)
	if err != nil {
		return nil, err
	}

	// A workdir the caller named is theirs and is never removed; only one this
	// tool created is, and -keep spares even that.
	dir, createdDir := opts.Dir, false
	if dir == "" {
		if dir, err = os.MkdirTemp("", "flip-qa-"); err != nil {
			return nil, fmt.Errorf("create the QA workdir: %w", err)
		}
		createdDir = true
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return nil, fmt.Errorf("resolve the QA workdir: %w", err)
	}
	// The server's working directory is what decides where the relative
	// data/journal.db it opens resolves to, so a named -dir is the one way
	// this tool could be pointed at a REAL operator record -- `-dir ..` from
	// e2e/ would make it the repository's own. An existing journal is
	// therefore a refusal, not something to open: this tool only ever creates
	// the journal it is going to throw away.
	journalPath := filepath.Join(dir, "data", "journal.db")
	if _, err := os.Stat(journalPath); err == nil {
		return nil, fmt.Errorf("%s already holds a journal; this tool only ever creates a disposable one, "+
			"so point -dir at an empty directory (or omit it for a fresh temp one)", dir)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("check %s for an existing journal: %w", journalPath, err)
	}
	// Anything created from here on is torn down unless the whole start
	// succeeds -- including a workdir -keep would otherwise have spared,
	// since a start that failed leaves nothing in it worth keeping.
	removeDir := createdDir && !opts.KeepDir
	var started bool
	defer func() {
		if !started && createdDir {
			_ = os.RemoveAll(dir)
		}
	}()

	addr := opts.Addr
	if addr == "" {
		if addr, err = hermetic.FreeLoopbackAddr(); err != nil {
			return nil, err
		}
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("address %q is not a host:port: %w", addr, err)
	}
	if net.ParseIP(host) == nil {
		return nil, fmt.Errorf("address %q must name a numeric host: the throwaway certificate is issued for an IP address", addr)
	}
	// Port 0 asks for a free ephemeral port, resolved here because the origin
	// and the certificate need the real one up front. This is what a script
	// wants: a fixed port can still be held by a stale launcher from an
	// earlier run, which is the commonest way a QA boot fails.
	if port == "0" {
		if port, err = portOn(host); err != nil {
			return nil, err
		}
		addr = net.JoinHostPort(host, port)
	}
	certFile, keyFile, err := hermetic.WriteSelfSignedCert(dir, host)
	if err != nil {
		return nil, err
	}
	mail, err := hermetic.StartMailServer(dir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if !started {
			mail.Stop()
		}
	}()
	plugin, err := newPluginRequest()
	if err != nil {
		return nil, err
	}
	cookieHashKey, err := randomHexKey()
	if err != nil {
		return nil, err
	}
	csrfKey, err := randomHexKey()
	if err != nil {
		return nil, err
	}
	recoveryKey, err := randomHexKey()
	if err != nil {
		return nil, err
	}
	recoveryKeyFile := filepath.Join(dir, "recovery.keys")
	if err := os.WriteFile(recoveryKeyFile, []byte("1 "+recoveryKey+"\n"), 0o600); err != nil {
		return nil, fmt.Errorf("write the refresh recovery key: %w", err)
	}

	s := &session{
		BaseURL:         "https://" + addr,
		Dir:             dir,
		JournalPath:     journalPath,
		CertFile:        certFile,
		KeyFile:         keyFile,
		RecoveryKeyFile: recoveryKeyFile,
		FlipBin:         bin,
		WebDist:         webDist,
		clockFile:       opts.ClockFile,
		Mail:            mail,
		Plugin:          plugin,
		cookieHashKey:   cookieHashKey,
		csrfKey:         csrfKey,
		serverOut:       &hermetic.LockedBuffer{},
		removeDir:       removeDir,
	}

	if opts.FakeStripeBin != "" {
		stripePort, portErr := freePortOn("127.0.0.1")
		if portErr != nil {
			return nil, portErr
		}
		stripeAddr := net.JoinHostPort("127.0.0.1", stripePort)
		s.FakeStripeURL = "http://" + stripeAddr
		args := []string{"-addr", stripeAddr, "-webhook", s.BaseURL + "/api/billing/stripe-webhook", "-cert", s.CertFile}
		if opts.ClockFile != "" {
			args = append(args, "-short-period-seconds", "120")
		}
		s.fakeStripe = exec.Command(opts.FakeStripeBin, args...)
		s.fakeStripe.Stdout, s.fakeStripe.Stderr = log, log
		if err := s.fakeStripe.Start(); err != nil {
			return nil, fmt.Errorf("start fake Stripe: %w", err)
		}
		defer func() {
			if !started {
				_ = s.fakeStripe.Process.Kill()
				_ = s.fakeStripe.Wait()
			}
		}()
		ready := false
		for i := 0; i < 50; i++ {
			resp, err := http.Get(s.FakeStripeURL + "/_fake/state")
			if err == nil {
				_ = resp.Body.Close()
				ready = resp.StatusCode == http.StatusOK
				if ready {
					break
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
		if !ready {
			return nil, errors.New("fake Stripe did not start")
		}
	}

	probe, err := s.newClient()
	if err != nil {
		return nil, err
	}
	// Each readiness attempt gets a short timeout of its own, well under
	// hermetic's overall deadline. The usual reason a QA run fails to start is
	// that something else already holds the address -- and that something may
	// accept the connection and then never answer, so a probe on the client's
	// ordinary timeout would outlast the deadline and hide the bind error the
	// server printed.
	probe.Timeout = 2 * time.Second

	env := s.serverEnv(addr)
	fmt.Fprintf(log, "starting %s scorer in %s\n", bin, dir)
	scorerOut := &hermetic.LockedBuffer{}
	s.scorer, err = hermetic.StartWeb(hermetic.WebOptions{
		Argv: []string{bin, "scorer"},
		Dir:  dir,
		Env:  env,
		Tee:  io.MultiWriter(s.serverOut, scorerOut),
		Ready: func() error {
			if !strings.Contains(scorerOut.String(), "publishing generations to") {
				return errors.New("not started")
			}
			return nil
		},
	})
	if err != nil {
		return nil, err
	}
	defer func() {
		if !started {
			s.scorer.Stop()
		}
	}()

	fmt.Fprintf(log, "starting %s web on %s\n", bin, addr)
	s.proc, err = hermetic.StartWeb(hermetic.WebOptions{
		Argv: []string{bin, "web"},
		Dir:  dir,
		Env:  env,
		Tee:  s.serverOut,
		Ready: func() error {
			resp, err := probe.Get(s.BaseURL + "/api/tax-config")
			if err != nil {
				return err
			}
			return resp.Body.Close()
		},
	})
	if err != nil {
		return nil, err
	}
	started = true
	return s, nil
}

// serverEnv is the complete environment the `flip web` and `flip scorer`
// processes run under:
// the developer's own environment, plus a valid FLIP_WEB_* deployment, plus
// the capture server's FLIP_MAIL_*.
//
// Some inherited variables are deliberately overwritten rather than passed
// through. FLIP_WEB_LOCAL_USER_ID is a retired setting that makes `flip web`
// refuse to start. An inherited FLIP_NOW would freeze ordinary QA sessions;
// only the explicit billing boundary clock file controls that journey. FLIP_WEB_ADDR and
// its siblings would point the server at somebody else's deployment
// configuration instead of this session's. FLIP_ERROR_REPORTING_* would send
// a disposable session's failures to a real provider project (ADR 0014). An
// inherited FLIP_GENERATION_DIR would publish this session's generations
// into somebody else's directory, or serve theirs; cleared, both processes
// use the workdir's data/generations.
func (s *session) serverEnv(addr string) []string {
	env := map[string]string{
		"FLIP_WEB_ADDR":            addr,
		"FLIP_WEB_ORIGIN":          s.BaseURL,
		"FLIP_WEB_TLS_CERT_FILE":   s.CertFile,
		"FLIP_WEB_TLS_KEY_FILE":    s.KeyFile,
		"FLIP_WEB_COOKIE_HASH_KEY": s.cookieHashKey,
		"FLIP_WEB_CSRF_KEY":        s.csrfKey,
		"FLIP_WEB_TRUSTED_PROXIES": "none",
		"FLIP_WEB_LOCAL_USER_ID":   "",
		"FLIP_NOW":                 "",
		"FLIP_STRIPE_SECRET_KEY":   "", "FLIP_STRIPE_WEBHOOK_SECRET": "", "FLIP_STRIPE_PRODUCT_ID": "",
		"FLIP_STRIPE_PRICE_MONTHLY": "", "FLIP_STRIPE_PRICE_ANNUAL": "", "FLIP_STRIPE_API_BASE": "",
		"FLIP_WEB_REFRESH_RECOVERY_KEY_FILE": s.RecoveryKeyFile,
		"FLIP_ERROR_REPORTING_DSN":           "",
		"FLIP_ERROR_REPORTING_ENVIRONMENT":   "",
		"FLIP_ERROR_REPORTING_CA_FILE":       "",
		"FLIP_GENERATION_DIR":                "",
	}
	if s.clockFile != "" {
		env["FLIP_NOW"] = "@" + s.clockFile
	}
	if s.FakeStripeURL != "" {
		env["FLIP_STRIPE_SECRET_KEY"] = "sk_test_flip"
		env["FLIP_STRIPE_WEBHOOK_SECRET"] = "whsec_test_flip"
		env["FLIP_STRIPE_PRODUCT_ID"] = "prod_test_flip"
		env["FLIP_STRIPE_PRICE_MONTHLY"] = "price_test_monthly"
		env["FLIP_STRIPE_PRICE_ANNUAL"] = "price_test_annual"
		env["FLIP_STRIPE_API_BASE"] = s.FakeStripeURL
	}
	for key, value := range s.Mail.MailEnv(s.BaseURL) {
		env[key] = value
	}
	out := make([]string, 0, len(os.Environ())+len(env))
	for _, entry := range os.Environ() {
		if key, _, ok := strings.Cut(entry, "="); ok {
			if _, overridden := env[key]; overridden {
				continue
			}
		}
		out = append(out, entry)
	}
	for key, value := range env {
		out = append(out, key+"="+value)
	}
	return out
}

// newClient returns an HTTP client that trusts this session's throwaway
// certificate and nothing else -- no skipped verification anywhere -- and
// carries a cookie jar so a sequence of requests behaves like a browser's.
// Redirects are not followed, so a caller sees each 3xx itself.
func (s *session) newClient() (*http.Client, error) {
	certPEM, err := os.ReadFile(s.CertFile)
	if err != nil {
		return nil, fmt.Errorf("read the QA certificate: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(certPEM) {
		return nil, fmt.Errorf("the QA certificate at %s holds no PEM certificate", s.CertFile)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		},
		Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

// close stops the server and the capture relay and removes the workdir it
// created. It is safe to call more than once.
func (s *session) close() {
	s.closeOnce.Do(func() {
		if s.proc != nil {
			s.proc.Stop()
		}
		if s.scorer != nil {
			s.scorer.Stop()
		}
		s.Mail.Stop()
		if s.fakeStripe != nil {
			_ = s.fakeStripe.Process.Kill()
			_ = s.fakeStripe.Wait()
		}
		if s.removeDir {
			_ = os.RemoveAll(s.Dir)
		}
	})
}

// follow reports every message the deployment delivers, and any new output
// from the server process, until ctx is done. It returns nil on
// cancellation: being asked to stop is not a failure.
func (s *session) follow(ctx context.Context, out reporter) error {
	printed, echoed := 0, 0
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-s.proc.Exited():
			if err := out.exited("flip web", s.serverOut.String()[echoed:]); err != nil {
				return err
			}
			if err := s.proc.ExitErr(); err != nil {
				return fmt.Errorf("flip web exited: %w", err)
			}
			return errors.New("flip web exited on its own; nothing asked it to stop")
		case <-s.scorer.Exited():
			if err := out.exited("flip scorer", s.serverOut.String()[echoed:]); err != nil {
				return err
			}
			if err := s.scorer.ExitErr(); err != nil {
				return fmt.Errorf("flip scorer exited: %w", err)
			}
			return errors.New("flip scorer exited on its own; nothing asked it to stop")
		case <-ticker.C:
			if output := s.serverOut.String(); len(output) > echoed {
				lines := strings.Split(strings.TrimRight(output[echoed:], "\n"), "\n")
				if err := out.serverOutput(lines); err != nil {
					return err
				}
				echoed = len(output)
			}
			messages := s.Mail.Messages()
			for i := printed; i < len(messages); i++ {
				if err := out.mail(i+1, messages[i]); err != nil {
					return err
				}
			}
			printed = len(messages)
		}
	}
}

// writeMessage renders one captured message the way a QA operator reads it:
// who it actually went to (the SMTP envelope, not a header), what it said it
// was, and the link it carried, transfer encoding already undone.
func writeMessage(w io.Writer, n int, msg hermetic.Message) {
	fmt.Fprintf(w, "\n  [mail %d] %s  to %s\n", n, msg.Received.Format("15:04:05"), strings.Join(msg.To, ", "))
	fmt.Fprintf(w, "           subject  %s\n", msg.Subject())
	links := msg.Links()
	if len(links) == 0 {
		fmt.Fprintf(w, "           link     (none: this message is an advisory)\n")
		return
	}
	for _, link := range links {
		fmt.Fprintf(w, "           link     %s\n", link)
	}
}

// freePortOn reserves and immediately releases an ephemeral port on host --
// the host the server will bind, so a port free on 127.0.0.1 is never
// assumed free on ::1 or 127.0.0.2. The server binds it moments later; the
// gap is the same one hermetic.FreeLoopbackAddr accepts.
func freePortOn(host string) (string, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		return "", fmt.Errorf("reserve a free port on %s: %w", host, err)
	}
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if closeErr := ln.Close(); err == nil && closeErr != nil {
		err = fmt.Errorf("close the reserved listener: %w", closeErr)
	}
	return port, err
}

// randomHexKey returns a fresh 32-byte key, hex-encoded as
// FLIP_WEB_COOKIE_HASH_KEY, FLIP_WEB_CSRF_KEY and a refresh recovery key line
// require. Generating one per
// session rather than reusing a fixture keeps a QA run's cookies worthless
// outside it.
func randomHexKey() (string, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return "", fmt.Errorf("generate a deployment key: %w", err)
	}
	return hex.EncodeToString(key), nil
}

// findRepoRoot walks up from the working directory looking for a directory
// containing cmd/flip -- the osrs-trader root, whose `e2e/` module this tool
// lives in.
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
			return "", errors.New("could not find the repository root (a directory containing cmd/flip); run this from inside the repository or pass -root")
		}
		dir = parent
	}
}

// flipBinFromEnv returns the binary FLIP_BIN names, or "" when it is unset.
//
// The e2e harness splits FLIP_BIN on spaces so a multi-word runner works
// (harness/cli.go). That cannot work here: a runner like `go run ./cmd/flip`
// resolves its module from the process's working directory, which for this
// tool's server is a throwaway workdir outside the module -- and the server
// locates its page shells relative to its own executable, which a runner does
// not have. So a multi-word value is refused rather than silently misused.
func flipBinFromEnv() (string, error) {
	raw := strings.TrimSpace(os.Getenv("FLIP_BIN"))
	if raw == "" {
		return "", nil
	}
	if len(strings.Fields(raw)) > 1 {
		return "", fmt.Errorf("FLIP_BIN=%q is a multi-word command, which this tool cannot use; "+
			"name a compiled binary with -bin instead", raw)
	}
	return raw, nil
}

// buildFlip compiles the CLI to <root>/bin/flip, which is both the documented
// build location and the only one from which the server resolves
// <root>/web/dist (internal/tradelog/web's defaultWebDist).
func buildFlip(root string, log io.Writer) (string, error) {
	out := filepath.Join(root, "bin", "flip")
	fmt.Fprintf(log, "building %s\n", out)
	cmd := exec.Command("go", "build", "-o", out, "./cmd/flip")
	cmd.Dir = root
	if combined, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build -o bin/flip ./cmd/flip: %w\n%s", err, combined)
	}
	return out, nil
}

// ensureWebDist resolves the page shells the same way the server will --
// beside the binary, at <bin>/../web/dist -- and builds them with npm when
// they are missing or force is set, installing web's dependencies first if a
// fresh checkout has none.
//
// Resolving it here rather than trusting <root>/web/dist is the point: a
// binary somewhere else would leave the running server serving nothing, and
// this is where that is still reportable.
func ensureWebDist(root, bin string, force bool, log io.Writer) (string, error) {
	dist := filepath.Join(filepath.Dir(bin), "..", "web", "dist")
	_, err := os.Stat(filepath.Join(dist, "index.html"))
	if err == nil && !force {
		return dist, nil
	}
	buildable := filepath.Join(root, "web", "dist")
	if dist != buildable {
		return "", fmt.Errorf("the server would look for page shells at %s (beside %s), which this tool cannot build; "+
			"use a binary at %s instead", dist, bin, filepath.Join(root, "bin", "flip"))
	}
	web := filepath.Join(root, "web")
	if _, err := os.Stat(filepath.Join(web, "node_modules")); err != nil {
		fmt.Fprintf(log, "installing the web dependencies in %s\n", web)
		cmd := exec.Command("npm", "ci")
		cmd.Dir = web
		if combined, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("npm ci in %s: %w\n%s", web, err, combined)
		}
	}
	fmt.Fprintf(log, "building the page shells in %s\n", web)
	cmd := exec.Command("npm", "run", "build")
	cmd.Dir = web
	if combined, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("npm run build in %s: %w\n%s", web, err, combined)
	}
	if _, err := os.Stat(filepath.Join(dist, "index.html")); err != nil {
		return "", fmt.Errorf("npm run build left no index.html in %s", dist)
	}
	return dist, nil
}
