package errorreport

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func routes(route string) bool { return route == "/login" || route == "unmatched" }

const validBody = `{"kind":"render","route":"/login","type":"TypeError",` +
	`"frames":[{"file":"index-Bx1_a.js","line":1,"column":2048},{"file":"vendor-9.js","line":3,"column":7}]}`

func TestDecodeAcceptsTheGrammar(t *testing.T) {
	got, err := Decode(strings.NewReader(validBody), routes)
	if err != nil {
		t.Fatalf("Decode = %v", err)
	}
	if got.Kind != KindRender || got.Route != "/login" || got.Type != "TypeError" || len(got.Frames) != 2 ||
		got.Frames[0] != (Frame{File: "index-Bx1_a.js", Line: 1, Column: 2048}) {
		t.Errorf("Decode = %+v", got)
	}
}

// Each refusal carries a canary where a careless grammar would let one
// through to the provider.
func TestDecodeRefusesAnythingOutsideTheGrammar(t *testing.T) {
	frames := func(n int) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = `{"file":"a.js","line":1,"column":1}`
		}
		return "[" + strings.Join(parts, ",") + "]"
	}
	for name, body := range map[string]string{
		"message":         `{"kind":"render","route":"/login","type":"Error","frames":[],"message":"canary-password"}`,
		"user":            `{"kind":"render","route":"/login","type":"Error","frames":[],"user":{"email":"canary@example.com"}}`,
		"url":             `{"kind":"render","route":"/login","type":"Error","frames":[],"url":"/authorize?request_id=canary"}`,
		"custom type":     `{"kind":"render","route":"/login","type":"canaryAccount","frames":[]}`,
		"route path":      `{"kind":"render","route":"/history?item=canary","type":"Error","frames":[]}`,
		"unknown kind":    `{"kind":"console","route":"/login","type":"Error","frames":[]}`,
		"frame url":       `{"kind":"render","route":"/login","type":"Error","frames":[{"file":"https://x/assets/a.js","line":1,"column":1}]}`,
		"frame query":     `{"kind":"render","route":"/login","type":"Error","frames":[{"file":"a.js?token=canary","line":1,"column":1}]}`,
		"frame traversal": `{"kind":"render","route":"/login","type":"Error","frames":[{"file":"..a.js","line":1,"column":1}]}`,
		"frame extra":     `{"kind":"render","route":"/login","type":"Error","frames":[{"file":"a.js","line":1,"column":1,"function":"canary"}]}`,
		"frame position":  `{"kind":"render","route":"/login","type":"Error","frames":[{"file":"a.js","line":0,"column":1}]}`,
		"missing frames":  `{"kind":"render","route":"/login","type":"Error"}`,
		"too many frames": `{"kind":"render","route":"/login","type":"Error","frames":` + frames(MaxFrames+1) + `}`,
		"trailing":        validBody + `{"message":"canary"}`,
		"array":           `[` + validBody + `]`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Decode(strings.NewReader(body), routes); err == nil {
				t.Errorf("Decode accepted %s", body)
			}
		})
	}
	if _, err := Decode(strings.NewReader(`{"kind":"render","route":"/login","type":"Error","frames":`+frames(MaxFrames)+`}`), routes); err != nil {
		t.Errorf("Decode refused %d frames: %v", MaxFrames, err)
	}
}

func env(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestLoadOptionalConfig(t *testing.T) {
	if _, configured, err := LoadOptionalConfig(env(nil)); configured || err != nil {
		t.Fatalf("no settings = %v, %v; want unconfigured", configured, err)
	}
	cfg, configured, err := LoadOptionalConfig(env(map[string]string{
		envDSN:         "https://0123456789abcdef@o1.ingest.de.sentry.io/4501",
		envEnvironment: "production",
	}))
	if err != nil || !configured {
		t.Fatalf("valid settings = %v, %v", configured, err)
	}
	if cfg.endpoint != "https://o1.ingest.de.sentry.io/api/4501/envelope/" || cfg.key != "0123456789abcdef" {
		t.Errorf("endpoint, key = %q, %q", cfg.endpoint, cfg.key)
	}
	if strings.Contains(cfg.String()+cfg.GoString(), "0123456789abcdef") {
		t.Error("Config's rendering includes the DSN key")
	}
	prefixed, _, err := LoadOptionalConfig(env(map[string]string{
		envDSN: "https://0123456789abcdef@errors.example.com/relay/12", envEnvironment: "qa",
	}))
	if err != nil || prefixed.endpoint != "https://errors.example.com/relay/api/12/envelope/" {
		t.Errorf("prefixed DSN endpoint = %q, %v", prefixed.endpoint, err)
	}

	const secret = "s3cr3tvalue1"
	for name, values := range map[string]map[string]string{
		"environment only": {envEnvironment: "production"},
		"dsn only":         {envDSN: "https://0123456789abcdef@sentry.example/1"},
		"http":             {envDSN: "http://0123456789abcdef@sentry.example/1", envEnvironment: "production"},
		"secret key":       {envDSN: "https://0123456789abcdef:" + secret + "@sentry.example/1", envEnvironment: "production"},
		"no project":       {envDSN: "https://0123456789abcdef@sentry.example", envEnvironment: "production"},
		"query":            {envDSN: "https://0123456789abcdef@sentry.example/1?x=" + secret, envEnvironment: "production"},
		"environment case": {envDSN: "https://0123456789abcdef@sentry.example/1", envEnvironment: "Production"},
		"missing ca file":  {envDSN: "https://0123456789abcdef@sentry.example/1", envEnvironment: "production", envCAFile: "/nonexistent/" + secret},
	} {
		t.Run(name, func(t *testing.T) {
			_, configured, err := LoadOptionalConfig(env(values))
			if err == nil || configured {
				t.Fatalf("LoadOptionalConfig = %v, %v; want a refusal", configured, err)
			}
			if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "0123456789abcdef") {
				t.Errorf("error %q repeats a configured value", err)
			}
		})
	}
}

// provider is a fake ingestion endpoint that records each envelope.
type provider struct {
	*httptest.Server
	mu       sync.Mutex
	received []*http.Request
	bodies   [][]byte
	respond  func(w http.ResponseWriter)
}

func newProvider(t *testing.T) *provider {
	t.Helper()
	p := &provider{respond: func(w http.ResponseWriter) { w.WriteHeader(http.StatusOK) }}
	p.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		p.mu.Lock()
		p.received = append(p.received, r)
		p.bodies = append(p.bodies, body)
		respond := p.respond
		p.mu.Unlock()
		respond(w)
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *provider) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.bodies)
}

func (p *provider) waitFor(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for p.count() < n {
		if time.Now().After(deadline) {
			t.Fatalf("provider received %d envelopes, want %d", p.count(), n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func relayTo(t *testing.T, p *provider, logs io.Writer) *Relay {
	t.Helper()
	cfg, _, err := LoadOptionalConfig(env(map[string]string{
		envDSN: "https://0123456789abcdef@" + strings.TrimPrefix(p.URL, "https://") + "/7", envEnvironment: "test",
	}))
	if err != nil {
		t.Fatal(err)
	}
	cfg.rootCAs = p.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	r := NewRelay(cfg, Site{Origin: "https://flip.example", Release: "abc123"}, log.New(logs, "", 0))
	t.Cleanup(r.Close)
	return r
}

func TestRelayDeliversAnEnvelopeBuiltOnlyFromTheReport(t *testing.T) {
	p := newProvider(t)
	r := relayTo(t, p, io.Discard)
	report, err := Decode(strings.NewReader(validBody), routes)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Submit(report) {
		t.Fatal("Submit dropped the first report")
	}
	p.waitFor(t, 1)

	req := p.received[0]
	if req.URL.Path != "/api/7/envelope/" || req.Header.Get("Content-Type") != "application/x-sentry-envelope" {
		t.Errorf("request = %s %s", req.URL.Path, req.Header.Get("Content-Type"))
	}
	if !strings.Contains(req.Header.Get("X-Sentry-Auth"), "sentry_key=0123456789abcdef") {
		t.Errorf("X-Sentry-Auth = %q", req.Header.Get("X-Sentry-Auth"))
	}
	for _, header := range []string{"Cookie", "Authorization", "Referer", "X-Csrf-Token", "X-Forwarded-For"} {
		if req.Header.Get(header) != "" {
			t.Errorf("relay sent %s", header)
		}
	}

	lines := bytes.Split(bytes.TrimSuffix(p.bodies[0], []byte("\n")), []byte("\n"))
	if len(lines) != 3 {
		t.Fatalf("envelope has %d lines, want header, item header, event", len(lines))
	}
	var item struct {
		Type   string `json:"type"`
		Length int    `json:"length"`
	}
	if err := json.Unmarshal(lines[1], &item); err != nil || item.Type != "event" || item.Length != len(lines[2]) {
		t.Errorf("item header = %s, %v", lines[1], err)
	}
	var got map[string]any
	if err := json.Unmarshal(lines[2], &got); err != nil {
		t.Fatal(err)
	}
	keys := []string{}
	for k := range got {
		keys = append(keys, k)
	}
	want := map[string]bool{"event_id": true, "timestamp": true, "platform": true, "level": true,
		"release": true, "environment": true, "tags": true, "exception": true}
	for _, k := range keys {
		if !want[k] {
			t.Errorf("event carries %q", k)
		}
	}
	if got["release"] != "abc123" || got["environment"] != "test" {
		t.Errorf("release, environment = %v, %v", got["release"], got["environment"])
	}
	tags, _ := got["tags"].(map[string]any)
	if len(tags) != 2 || tags["route"] != "/login" || tags["failure"] != "render" {
		t.Errorf("tags = %v", tags)
	}
	var event event
	if err := json.Unmarshal(lines[2], &event); err != nil {
		t.Fatal(err)
	}
	frames := event.Exception.Values[0].Stacktrace.Frames
	if len(frames) != 2 || frames[0].AbsPath != "https://flip.example/assets/vendor-9.js" ||
		frames[1] != (frame{Filename: "/assets/index-Bx1_a.js", AbsPath: "https://flip.example/assets/index-Bx1_a.js", Lineno: 1, Colno: 2048, InApp: true}) {
		t.Errorf("frames = %+v, want outermost first under the canonical origin", frames)
	}
	if v := event.Exception.Values[0]; v.Type != "TypeError" || v.Value != summaries[KindRender] {
		t.Errorf("exception = %q %q", v.Type, v.Value)
	}
}

func TestRelayKeepsDeliveringAfterTheProviderFails(t *testing.T) {
	p := newProvider(t)
	var logs bytes.Buffer
	var logMu sync.Mutex
	r := relayTo(t, p, writerFunc(func(b []byte) (int, error) {
		logMu.Lock()
		defer logMu.Unlock()
		return logs.Write(b)
	}))
	report, _ := Decode(strings.NewReader(validBody), routes)

	p.respond = func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) }
	r.Submit(report)
	p.waitFor(t, 1)
	p.mu.Lock()
	p.respond = func(w http.ResponseWriter) { w.WriteHeader(http.StatusOK) }
	p.mu.Unlock()
	r.Submit(report)
	p.waitFor(t, 2)
	logMu.Lock()
	defer logMu.Unlock()
	if !strings.Contains(logs.String(), "status 503") {
		t.Errorf("log = %q, want the refusal recorded", logs.String())
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

func TestRelaySubmitNeverWaitsOnAHungProvider(t *testing.T) {
	p := newProvider(t)
	release := make(chan struct{})
	p.respond = func(w http.ResponseWriter) { <-release }
	t.Cleanup(func() { close(release) })
	r := relayTo(t, p, io.Discard)
	report, _ := Decode(strings.NewReader(validBody), routes)

	start := time.Now()
	kept := 0
	for range queueSize * 2 {
		if r.Submit(report) {
			kept++
		}
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("Submit took %s against a hung provider", elapsed)
	}
	if kept > queueSize+1 || kept < queueSize {
		t.Errorf("kept %d reports, want the queue (%d) plus at most the one in flight", kept, queueSize)
	}
}

func TestRelayPausesWhileTheProviderRateLimits(t *testing.T) {
	p := newProvider(t)
	p.respond = func(w http.ResponseWriter) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
	}
	r := relayTo(t, p, io.Discard)
	report, _ := Decode(strings.NewReader(validBody), routes)
	r.Submit(report)
	p.waitFor(t, 1)
	for range 3 {
		r.Submit(report)
	}
	time.Sleep(200 * time.Millisecond)
	if p.count() != 1 {
		t.Errorf("provider received %d envelopes during its Retry-After, want 1", p.count())
	}
}

func TestRelayRefusesReportsAfterClose(t *testing.T) {
	p := newProvider(t)
	r := relayTo(t, p, io.Discard)
	r.Close()
	report, _ := Decode(strings.NewReader(validBody), routes)
	if r.Submit(report) {
		t.Error("Submit kept a report after Close")
	}
}

// The readiness probe dials the DSN's host, on 443 unless it names a port.
func TestTLSProbeTarget(t *testing.T) {
	for dsn, want := range map[string]string{
		"https://0123456789abcdef@o1.ingest.de.sentry.io/4501": "o1.ingest.de.sentry.io:443",
		"https://0123456789abcdef@127.0.0.1:8443/relay/12":     "127.0.0.1:8443",
	} {
		cfg, _, err := LoadOptionalConfig(env(map[string]string{envDSN: dsn, envEnvironment: "qa"}))
		if err != nil {
			t.Fatal(err)
		}
		target := cfg.TLSProbeTarget()
		if target.Addr != want || target.ServerName != strings.Split(want, ":")[0] {
			t.Errorf("%s: target = %q for %q, want %q", dsn, target.Addr, target.ServerName, want)
		}
	}
}
