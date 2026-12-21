package e2e

// The compiled `flip web` relays browser failure reports to the
// hosted provider (ADR 0014). A fake provider stands in for the hosted
// ingestion endpoint, trusted through FLIP_ERROR_REPORTING_CA_FILE exactly as
// a private-CA provider would be. These tests hold what reaches it -- a
// failure in the real built bundle, under the canonical origin, with no
// request data -- and that a provider outage leaves pages, sign-in and the
// report route itself answering. web/tests/reporting.pw.ts covers what the
// browser sends.

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

const reportingCanary = "canary-282-relay"

// fakeProvider is a Sentry-protocol envelope endpoint that records what it
// receives and answers with respond.
type fakeProvider struct {
	*httptest.Server
	mu        sync.Mutex
	envelopes [][]byte
	headers   []http.Header
	respond   func(http.ResponseWriter)
}

func newFakeProvider(t *testing.T) *fakeProvider {
	t.Helper()
	p := &fakeProvider{respond: func(w http.ResponseWriter) { w.WriteHeader(http.StatusOK) }}
	p.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		p.mu.Lock()
		if r.URL.Path == "/api/282/envelope/" {
			p.envelopes = append(p.envelopes, body)
			p.headers = append(p.headers, r.Header.Clone())
		}
		respond := p.respond
		p.mu.Unlock()
		respond(w)
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *fakeProvider) setRespond(respond func(http.ResponseWriter)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.respond = respond
}

func (p *fakeProvider) received() ([][]byte, []http.Header) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([][]byte{}, p.envelopes...), append([]http.Header{}, p.headers...)
}

func (p *fakeProvider) waitFor(t *testing.T, n int) [][]byte {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got, _ := p.received()
		if len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("provider received %d envelopes, want %d", len(got), n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// reportingEnv points a server at p.
func reportingEnv(t *testing.T, p *fakeProvider) map[string]string {
	t.Helper()
	caFile := filepath.Join(t.TempDir(), "provider-ca.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: p.Certificate().Raw})
	if err := os.WriteFile(caFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"FLIP_ERROR_REPORTING_DSN":         "https://0123456789abcdef0123456789abcdef@" + strings.TrimPrefix(p.URL, "https://") + "/282",
		"FLIP_ERROR_REPORTING_ENVIRONMENT": "e2e",
		"FLIP_ERROR_REPORTING_CA_FILE":     caFile,
	}
}

// postReport sends a report as the web client does: same origin, JSON, no
// credentials. headers add what a careless client might also attach.
func postReport(t *testing.T, proc *harness.WebProcess, body string, headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/client-errors", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", proc.BaseURL)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Transport: proc.Client.Transport, Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST /api/client-errors: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp
}

// builtBundle is the entry script the served login shell loads.
func builtBundle(t *testing.T, proc *harness.WebProcess) string {
	t.Helper()
	resp, err := proc.Client.Get(proc.BaseURL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	shell, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	match := regexp.MustCompile(`src="/assets/([A-Za-z0-9_.-]+\.js)"`).FindSubmatch(shell)
	if match == nil {
		t.Fatalf("the login shell loads no built bundle: %s", shell)
	}
	return string(match[1])
}

func TestWebRelaysABrowserFailureWithoutRequestData(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	provider := newFakeProvider(t)
	proc := w.StartWeb(t, reportingEnv(t, provider))
	if strings.Contains(proc.Stdout(), "error reporting is not configured") {
		t.Errorf("a configured server says reporting is off:\n%s", proc.Stdout())
	}

	bundle := builtBundle(t, proc)
	resp, err := proc.Client.Get(proc.BaseURL + "/assets/" + bundle + ".map")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET the bundle's source map = %d, want 404", resp.StatusCode)
	}

	// A credential is refused before anything is forwarded.
	if resp := postReport(t, proc, `{"kind":"render","route":"/login","type":"Error","frames":[]}`,
		map[string]string{"Cookie": "session=" + reportingCanary}); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("report with a cookie = %d, want 400", resp.StatusCode)
	}

	body := `{"kind":"render","route":"/authorize","type":"TypeError","frames":[{"file":"` + bundle + `","line":1,"column":4096}]}`
	resp = postReport(t, proc, body, map[string]string{
		"Referer":      proc.BaseURL + "/authorize?request_id=" + reportingCanary,
		"User-Agent":   "Mozilla/5.0 " + reportingCanary,
		"X-CSRF-Token": reportingCanary,
	})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /api/client-errors = %d, want 202", resp.StatusCode)
	}

	provider.waitFor(t, 1)
	time.Sleep(200 * time.Millisecond)
	envelopes, headers := provider.received()
	if len(envelopes) != 1 {
		t.Fatalf("provider received %d envelopes, want only the credential-free report", len(envelopes))
	}
	raw := envelopes[0]
	var allHeaders bytes.Buffer
	_ = headers[0].Write(&allHeaders)
	for what, data := range map[string]string{"envelope": string(raw), "headers": allHeaders.String()} {
		if strings.Contains(data, reportingCanary) || strings.Contains(data, "request_id") {
			t.Errorf("provider %s carries request data:\n%s", what, data)
		}
	}
	if headers[0].Get("Cookie") != "" || headers[0].Get("Referer") != "" {
		t.Errorf("provider request headers = %v", headers[0])
	}

	lines := bytes.Split(bytes.TrimSpace(raw), []byte("\n"))
	if len(lines) != 3 {
		t.Fatalf("envelope = %q, want header, item header and event", raw)
	}
	var event struct {
		Environment string            `json:"environment"`
		Release     string            `json:"release"`
		Tags        map[string]string `json:"tags"`
		User        any               `json:"user"`
		Request     any               `json:"request"`
		Exception   struct {
			Values []struct {
				Type       string `json:"type"`
				Stacktrace struct {
					Frames []struct {
						AbsPath string `json:"abs_path"`
						Lineno  int    `json:"lineno"`
						Colno   int    `json:"colno"`
					} `json:"frames"`
				} `json:"stacktrace"`
			} `json:"values"`
		} `json:"exception"`
	}
	if err := json.Unmarshal(lines[2], &event); err != nil {
		t.Fatalf("decode event: %v\n%s", err, lines[2])
	}
	if event.Environment != "e2e" || event.Tags["route"] != "/authorize" || event.Tags["failure"] != "render" ||
		event.User != nil || event.Request != nil {
		t.Errorf("event = %s", lines[2])
	}
	if len(event.Exception.Values) != 1 || event.Exception.Values[0].Type != "TypeError" ||
		len(event.Exception.Values[0].Stacktrace.Frames) != 1 {
		t.Fatalf("exception = %s", lines[2])
	}
	frame := event.Exception.Values[0].Stacktrace.Frames[0]
	if frame.AbsPath != proc.BaseURL+"/assets/"+bundle || frame.Lineno != 1 || frame.Colno != 4096 {
		t.Errorf("frame = %+v, want the served bundle under the canonical origin", frame)
	}
}

func TestWebKeepsServingThroughAProviderOutage(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	const owner = "28228228-2282-4282-8282-282282282282"
	seedLoginFixture(t, w, owner, "reporting-outage@example.com", "active", true)
	provider := newFakeProvider(t)
	hung := make(chan struct{})
	t.Cleanup(func() { close(hung) })
	provider.setRespond(func(http.ResponseWriter) { <-hung })
	proc := w.StartWeb(t, reportingEnv(t, provider))

	report := `{"kind":"unhandled-rejection","route":"/login","type":"Error","frames":[]}`
	start := time.Now()
	for range 5 {
		if resp := postReport(t, proc, report, nil); resp.StatusCode != http.StatusAccepted {
			t.Fatalf("report while the provider hangs = %d, want 202", resp.StatusCode)
		}
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("five reports took %s while the provider hung", elapsed)
	}
	provider.waitFor(t, 1)

	resp, err := proc.Client.Get(proc.BaseURL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /login during the outage = %d", resp.StatusCode)
	}
	if resp := e2eLogin(t, proc, "reporting-outage@example.com", loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Errorf("sign-in during the outage = %d", resp.StatusCode)
	}

	provider.setRespond(func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) })
	if resp := postReport(t, proc, report, nil); resp.StatusCode != http.StatusAccepted {
		t.Errorf("report while the provider refuses = %d, want 202", resp.StatusCode)
	}
}

func TestWebErrorReportingIsOptionalButNeverPartial(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	proc := w.StartWeb(t, nil)
	if !strings.Contains(proc.Stdout(), "Browser error reporting is not configured") {
		t.Errorf("stdout does not say reporting is off:\n%s", proc.Stdout())
	}
	if resp := postReport(t, proc, `{"kind":"render","route":"/","type":"Error","frames":[]}`, nil); resp.StatusCode != http.StatusAccepted {
		t.Errorf("report without reporting = %d, want 202", resp.StatusCode)
	}

	const key = "0123456789abcdef0123456789abcdef"
	env := harness.ValidWebEnv(t, w.Dir, harness.FreeLoopbackAddr(t))
	env["FLIP_ERROR_REPORTING_DSN"] = "https://" + key + "@errors.invalid/282"
	res := assertWebFailsClosed(t, w, env)
	if !contains(res.Stderr, "FLIP_ERROR_REPORTING_ENVIRONMENT") || contains(res.Stderr+res.Stdout, key) {
		t.Errorf("partial reporting configuration stderr:\n%s", res.Stderr)
	}
}
