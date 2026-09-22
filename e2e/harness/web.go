package harness

// web.go extends the harness with a real HTTPS front for `flip web`:
// generating a throwaway TLS certificate, resolving a free loopback port,
// starting the compiled binary as a background process with a complete
// FLIP_WEB_* environment, and handing the test a cookie-jar-carrying
// *http.Client to drive it with arbitrary methods and headers. See
// e2e/cli_web_test.go, which this exists for (issue #28's acceptance
// criteria: "Extend the compiled-server e2e harness with a test HTTPS
// front, cookie jars, arbitrary methods and headers, and redirect
// control").
//
// RunRawEnv (cli.go) already covers the FAIL-CLOSED half of `flip web`'s
// contract -- run it to completion with an incomplete/malformed FLIP_WEB_*
// environment and inspect its exit code/stderr/created files, exactly like
// every other black-box invocation in this harness. This file is only for
// the POSITIVE half: a complete, valid configuration that actually binds a
// listener and must be driven with a real TLS client, not a one-shot
// Run/RunRaw.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// WebProcess is a `flip web` instance started with a valid deployment
// configuration and (per StartWeb's readiness wait) already accepting
// connections.
type WebProcess struct {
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
	// destination -- "redirect control" per issue #28's acceptance
	// criteria.
	Client *http.Client

	t      *testing.T
	cmd    *exec.Cmd
	stdout *strings.Builder
	stderr *strings.Builder
}

// ValidWebEnv returns a complete, valid FLIP_WEB_* environment for
// dir/addr: a fresh self-signed certificate, an origin matching addr
// exactly, and random 32-byte keys. Callers layer overrides on top (env
// param to StartWeb/RunRawEnv) to break exactly one setting.
func ValidWebEnv(t *testing.T, dir, addr string) map[string]string {
	t.Helper()
	certFile, keyFile := WriteSelfSignedCert(t, dir, "127.0.0.1")
	return map[string]string{
		"FLIP_WEB_ADDR":            addr,
		"FLIP_WEB_ORIGIN":          "https://" + addr,
		"FLIP_WEB_TLS_CERT_FILE":   certFile,
		"FLIP_WEB_TLS_KEY_FILE":    keyFile,
		"FLIP_WEB_COOKIE_HASH_KEY": hex.EncodeToString(repeatByte(0x11, 32)),
		"FLIP_WEB_CSRF_KEY":        hex.EncodeToString(repeatByte(0x22, 32)),
		"FLIP_WEB_TRUSTED_PROXIES": "",
		"FLIP_WEB_LOCAL_USER_ID":   "",
	}
}

// StartWeb starts `flip web` in the background with a valid deployment
// configuration (a fresh self-signed certificate and a free loopback
// port), applies env on top of that default (so a test can name its own
// FLIP_WEB_TRUSTED_PROXIES, or override the origin to test a mismatch
// against its OWN claimed origin while the server still binds under the
// real one -- see cli_web_test.go), and blocks until the server answers
// GET /api/tax-config or the process exits, whichever comes first. It
// fails the test outright if the server never becomes reachable; a test
// about a configuration that should fail closed belongs on RunRawEnv
// instead (see this file's package doc comment), not here.
//
// The process and its journal.db (if any -- a healthy T1 server never
// creates one, see docs/architecture.md) are cleaned up automatically.
func (w *Workdir) StartWeb(t *testing.T, env map[string]string) *WebProcess {
	t.Helper()
	addr := FreeLoopbackAddr(t)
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

	bin := flipBin()
	fullArgs := append(append([]string{}, bin[1:]...), "web")
	cmd := exec.Command(bin[0], fullArgs...)
	cmd.Dir = w.Dir
	cmdEnv := w.Env("", 0)
	for k, v := range full {
		cmdEnv = replaceEnv(cmdEnv, k, v)
	}
	cmd.Env = cmdEnv
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start flip web: %v", err)
	}

	p := &WebProcess{
		BaseURL: baseURL,
		Client: &http.Client{
			Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		t: t, cmd: cmd, stdout: &stdout, stderr: &stderr,
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("new cookie jar: %v", err)
	}
	p.Client.Jar = jar

	t.Cleanup(p.stop)

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cmd.ProcessState != nil {
			t.Fatalf("flip web exited before becoming reachable (code %d)\nstdout:\n%s\nstderr:\n%s",
				cmd.ProcessState.ExitCode(), stdout.String(), stderr.String())
		}
		resp, err := p.Client.Get(baseURL + "/api/tax-config")
		if err == nil {
			resp.Body.Close()
			return p
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("flip web never became reachable at %s\nstdout:\n%s\nstderr:\n%s", baseURL, stdout.String(), stderr.String())
	return nil
}

// Stop terminates the process early (a test that wants to start a SECOND
// `flip web` instance over the same journal.db -- e.g. a restart/durability
// test -- calls this before its own w.StartWeb). It is safe to call more
// than once; t.Cleanup still calls the same underlying stop automatically,
// so a test that stops a process itself does not need to skip cleanup.
func (p *WebProcess) Stop() { p.stop() }

// stop terminates the process gracefully (SIGTERM, matching web.go's own
// signal.NotifyContext shutdown path) and waits for it to exit, falling
// back to Kill if it does not exit promptly.
func (p *WebProcess) stop() {
	if p.cmd.Process == nil {
		return
	}
	_ = p.cmd.Process.Signal(os.Interrupt)
	done := make(chan struct{})
	go func() { _ = p.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = p.cmd.Process.Kill()
		<-done
	}
}

// Stdout/Stderr return everything the process has printed so far --
// useful for asserting "Serving on" appeared, or inspecting a startup
// failure's message.
func (p *WebProcess) Stdout() string { return StripANSI(p.stdout.String()) }
func (p *WebProcess) Stderr() string { return StripANSI(p.stderr.String()) }

// PID is the live process id, for the same OS-process-listing assertions
// Process.PID (cli.go) supports for ordinary invocations.
func (p *WebProcess) PID() int {
	if p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

// FreeLoopbackAddr reserves an ephemeral loopback port and returns its
// "host:port" address, closing the listener immediately. There is a
// narrow race with anything else grabbing the same port before the real
// server binds it, acceptable for a test.
func FreeLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve a free port: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("close reserved listener: %v", err)
	}
	return addr
}

// WriteSelfSignedCert writes a throwaway self-signed ECDSA certificate/key
// pair for host into dir, returning both file paths.
func WriteSelfSignedCert(t *testing.T, dir, host string) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: host},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(host); ip != nil {
		template.IPAddresses = []net.IP{ip}
	} else {
		template.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	certFile = filepath.Join(dir, fmt.Sprintf("web-cert-%d.pem", time.Now().UnixNano()))
	keyFile = filepath.Join(dir, fmt.Sprintf("web-key-%d.pem", time.Now().UnixNano()))
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certFile, keyFile
}

func repeatByte(b byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = b
	}
	return out
}
