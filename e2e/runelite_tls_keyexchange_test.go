package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestRuneLiteOkHttpKeyExchange shows which key exchange RuneLite's HTTP
// client negotiates on the JVM it runs on (docs/deployment.md, RuneLite key
// exchange). The Java half, TlsKeyExchangeProbeTest, is OkHttp over the
// runtime's JSSE with its default named groups; this side runs two servers
// and reads each handshake's ClientHello and chosen group:
//
//   - hybrid: Go's defaults, which prefer X25519MLKEM768. A runtime that
//     offers the hybrid group must negotiate it; one that does not falls back
//     to a classical group, and a Go client on the same server still gets
//     the hybrid group, so the fallback is the client's limit.
//   - classical: X25519 and NIST curves only, the fallback every runtime
//     must keep completing.
//
// Gradle runs on the JDK it finds, JDK 11 in CI. FLIP_TLS_PROBE_JAVA_HOME
// forks the Java half under another runtime, such as a RuneLite release's
// bundled JRE, and FLIP_TLS_PROBE_EXPECT=hybrid|classical then asserts what
// that runtime should negotiate.
func TestRuneLiteOkHttpKeyExchange(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ca := newVerifyAuthority(t, "RuneLite key exchange CA")
	caFile := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	leaf := loopbackLeaf(t, ca)
	hybrid := startGroupRecorder(t, leaf, nil)
	classical := startGroupRecorder(t, leaf, []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384})

	// The Go client offers the hybrid group, so the hybrid server's choice
	// is real before the JVM is judged against it.
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)
	goClient := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	resp, err := goClient.Get(hybrid.url)
	if err != nil {
		t.Fatalf("Go client against the hybrid server: %v", err)
	}
	_ = resp.Body.Close()
	if got := hybrid.last(t).group; got != tls.X25519MLKEM768 {
		t.Fatalf("Go client negotiated %v with the hybrid server, want X25519MLKEM768", got)
	}

	reportFile := filepath.Join(dir, "jvm-report.properties")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	// --rerun: the inputs that matter here are environment variables, which
	// Gradle's up-to-date check does not see.
	cmd := exec.CommandContext(ctx, "./gradlew", "test", "--tests", "com.qualityflippingalgorithm.TlsKeyExchangeProbeTest", "--rerun", "--no-daemon")
	cmd.Dir = filepath.Join(root, "runelite-plugin")
	// Read here, not only inherited by Gradle, so go test's cache keys on it.
	cmd.Env = append(os.Environ(),
		"FLIP_TLS_PROBE_JAVA_HOME="+os.Getenv("FLIP_TLS_PROBE_JAVA_HOME"),
		"FLIP_TLS_PROBE_REPORT="+reportFile,
		"FLIP_TLS_PROBE_CA_FILE="+caFile,
		"FLIP_TLS_PROBE_URLS=hybrid="+hybrid.url+",classical="+classical.url)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Run(); err != nil {
		t.Fatalf("RuneLite OkHttp probe: %v\n%s", err, output.String())
	}
	report := readProperties(t, reportFile)
	runtime := report["java.runtime.version"]
	if runtime == "" {
		t.Fatalf("the JVM report records no runtime version: %v", report)
	}

	fromJVM := hybrid.last(t)
	classicalFromJVM := classical.last(t)
	offersHybrid := slices.Contains(fromJVM.offered, tls.X25519MLKEM768)
	t.Logf("JVM %s (%s, %s) with %s: hybrid server negotiated %v, classical server %v; ClientHello groups %v",
		runtime, report["java.vendor"], report["os.arch"], report["okhttp.version"], fromJVM.group, classicalFromJVM.group, fromJVM.offered)

	for name, conn := range map[string]handshakeRecord{"hybrid": fromJVM, "classical": classicalFromJVM} {
		if report[name+".group"] != conn.group.String() || report[name+".protocol"] != "TLSv1.3" {
			t.Errorf("%s: JVM saw %s with %q, server negotiated TLS 1.3 with %v",
				name, report[name+".protocol"], report[name+".group"], conn.group)
		}
	}
	if isHybridGroup(classicalFromJVM.group) {
		t.Errorf("classical server negotiated %v", classicalFromJVM.group)
	}
	if offersHybrid && fromJVM.group != tls.X25519MLKEM768 {
		t.Errorf("JVM %s offers X25519MLKEM768 but negotiated %v with a server preferring it", runtime, fromJVM.group)
	}
	if !offersHybrid && isHybridGroup(fromJVM.group) {
		t.Errorf("JVM %s negotiated %v without offering it", runtime, fromJVM.group)
	}

	switch want := os.Getenv("FLIP_TLS_PROBE_EXPECT"); want {
	case "":
	case "hybrid", "classical":
		if got := map[bool]string{true: "hybrid", false: "classical"}[isHybridGroup(fromJVM.group)]; got != want {
			t.Errorf("JVM %s negotiated %v (%s), FLIP_TLS_PROBE_EXPECT=%s", runtime, fromJVM.group, got, want)
		}
	default:
		t.Fatalf("FLIP_TLS_PROBE_EXPECT=%q, want hybrid or classical", want)
	}
}

// isHybridGroup matches every ML-KEM hybrid by name, including those newer
// than this module's go directive.
func isHybridGroup(group tls.CurveID) bool {
	return strings.Contains(group.String(), "MLKEM")
}

// handshakeRecord is one connection as the server saw it.
type handshakeRecord struct {
	offered []tls.CurveID
	group   tls.CurveID
}

// groupRecorder is an HTTPS server that answers each request with the group
// its handshake negotiated and remembers the ClientHello's offered groups.
type groupRecorder struct {
	url string

	mu      sync.Mutex
	offered map[string][]tls.CurveID // by remote address
	records []handshakeRecord
}

func startGroupRecorder(t *testing.T, leaf tls.Certificate, groups []tls.CurveID) *groupRecorder {
	t.Helper()
	g := &groupRecorder{offered: map[string][]tls.CurveID{}}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.records = append(g.records, handshakeRecord{offered: g.offered[r.RemoteAddr], group: r.TLS.CurveID})
		g.mu.Unlock()
		fmt.Fprint(w, r.TLS.CurveID.String())
	}))
	srv.TLS = &tls.Config{
		Certificates:     []tls.Certificate{leaf},
		CurvePreferences: groups,
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			g.mu.Lock()
			g.offered[hello.Conn.RemoteAddr().String()] = slices.Clone(hello.SupportedCurves)
			g.mu.Unlock()
			return nil, nil
		},
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	g.url = srv.URL + "/"
	return g
}

func (g *groupRecorder) last(t *testing.T) handshakeRecord {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.records) == 0 {
		t.Fatalf("%s received no request", g.url)
	}
	return g.records[len(g.records)-1]
}

// readProperties reads the Java half's report: key=value lines, with
// Properties' escaping limited to what its values contain.
func readProperties(t *testing.T, path string) map[string]string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	props := map[string]string{}
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "#") {
			continue
		}
		if key, value, ok := strings.Cut(line, "="); ok {
			props[key] = strings.NewReplacer(`\:`, ":", `\=`, "=", `\\`, `\`).Replace(value)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return props
}
