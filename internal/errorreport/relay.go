package errorreport

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/tlsprobe"
)

const (
	// queueSize bounds reports waiting for the provider; more are dropped.
	queueSize = 64
	// sendTimeout bounds one delivery, so a hung provider holds the sender
	// for seconds rather than for the life of the queue.
	sendTimeout = 5 * time.Second
	// maxPause caps a provider's Retry-After.
	maxPause = 10 * time.Minute
)

// Site is what the server, not the browser, knows about the failing page.
type Site struct {
	// Origin is the canonical origin; frames are absolute URLs under it so
	// the provider matches them to source maps uploaded with `~/assets`.
	Origin string
	// Release identifies the deployed build; empty omits it.
	Release string
}

// Relay delivers Reports to the provider on one background sender.
type Relay struct {
	cfg    Config
	site   Site
	client *http.Client
	logger *log.Logger
	now    func() time.Time

	queue  chan Report
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	paused time.Time
}

// relayTLSConfig keeps Go's default key-exchange groups, which offer the
// hybrid X25519MLKEM768 first; TLSProbeTarget shares it so the readiness
// probe offers what a delivery does.
func relayTLSConfig(cfg Config) *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: cfg.rootCAs}
}

// TLSProbeTarget is the provider connection as the Relay makes it. The probe
// only handshakes, so no envelope or DSN key is sent.
func (c Config) TLSProbeTarget() tlsprobe.Target {
	u, _ := url.Parse(c.endpoint) // built by parseDSN
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return tlsprobe.Target{
		Name:       "error-relay",
		Addr:       net.JoinHostPort(u.Hostname(), port),
		ServerName: u.Hostname(),
		Mode:       tlsprobe.HTTPS,
		Config:     relayTLSConfig(c),
	}
}

// NewRelay starts the sender. Close stops it.
func NewRelay(cfg Config, site Site, logger *log.Logger) *Relay {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = relayTLSConfig(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	r := &Relay{
		cfg:  cfg,
		site: site,
		// No jar and no redirects: the request carries only what send sets.
		client: &http.Client{
			Transport:     transport,
			Timeout:       sendTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		logger: logger,
		now:    time.Now,
		queue:  make(chan Report, queueSize),
		ctx:    ctx,
		cancel: cancel,
		done:   make(chan struct{}),
	}
	go r.run()
	return r
}

// Submit enqueues report without waiting and reports whether it was kept.
func (r *Relay) Submit(report Report) bool {
	if r.ctx.Err() != nil {
		return false
	}
	select {
	case r.queue <- report:
		return true
	default:
		return false
	}
}

// Close abandons queued reports and waits for an in-flight delivery to stop.
func (r *Relay) Close() {
	r.cancel()
	<-r.done
}

func (r *Relay) run() {
	defer close(r.done)
	for {
		select {
		case <-r.ctx.Done():
			return
		case report := <-r.queue:
			if r.now().Before(r.paused) {
				continue
			}
			r.send(report)
		}
	}
}

func (r *Relay) send(report Report) {
	body, err := r.envelope(report)
	if err != nil {
		r.logger.Printf("flip web: error report not built: %v", err)
		return
	}
	req, err := http.NewRequestWithContext(r.ctx, http.MethodPost, r.cfg.endpoint, bytes.NewReader(body))
	if err != nil {
		r.logger.Print("flip web: error report request not built")
		return
	}
	req.Header.Set("Content-Type", "application/x-sentry-envelope")
	req.Header.Set("User-Agent", "qfa-relay/1")
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_client=qfa-relay/1, sentry_key="+r.cfg.key)
	resp, err := r.client.Do(req)
	if err != nil {
		if r.ctx.Err() == nil {
			// The transport error names the endpoint, not the report.
			r.logger.Printf("flip web: error report not delivered: %v", err)
		}
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		pause := time.Minute
		if seconds, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && seconds > 0 {
			pause = time.Duration(seconds) * time.Second
		}
		r.paused = r.now().Add(min(pause, maxPause))
		r.logger.Printf("flip web: error reporting paused for %s by the provider", min(pause, maxPause))
	case resp.StatusCode >= 300:
		r.logger.Printf("flip web: error report refused with status %d", resp.StatusCode)
	}
}

// event is the provider's event, built only from a Report and the Site.
type event struct {
	EventID     string            `json:"event_id"`
	Timestamp   string            `json:"timestamp"`
	Platform    string            `json:"platform"`
	Level       string            `json:"level"`
	Release     string            `json:"release,omitempty"`
	Environment string            `json:"environment"`
	Tags        map[string]string `json:"tags"`
	Exception   struct {
		Values []exception `json:"values"`
	} `json:"exception"`
}

type exception struct {
	Type      string `json:"type"`
	Value     string `json:"value"`
	Mechanism struct {
		Type    string `json:"type"`
		Handled bool   `json:"handled"`
	} `json:"mechanism"`
	Stacktrace struct {
		Frames []frame `json:"frames"`
	} `json:"stacktrace"`
}

type frame struct {
	Filename string `json:"filename"`
	AbsPath  string `json:"abs_path"`
	Lineno   int    `json:"lineno"`
	Colno    int    `json:"colno"`
	InApp    bool   `json:"in_app"`
}

// summaries title an event by how it failed, standing in for the message a
// Report never carries.
var summaries = map[Kind]string{
	KindRender:             "A page failed to render",
	KindUncaught:           "An uncaught error reached the page",
	KindUnhandledRejection: "A promise rejection was not handled",
}

func (r *Relay) envelope(report Report) ([]byte, error) {
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	now := r.now().UTC().Format(time.RFC3339Nano)
	e := event{
		EventID:     hex.EncodeToString(id),
		Timestamp:   now,
		Platform:    "javascript",
		Level:       "error",
		Release:     r.site.Release,
		Environment: r.cfg.Environment,
		Tags:        map[string]string{"route": report.Route, "failure": string(report.Kind)},
	}
	x := exception{Type: report.Type, Value: summaries[report.Kind]}
	x.Mechanism.Type = string(report.Kind)
	x.Mechanism.Handled = report.Kind == KindRender
	// The provider orders frames outermost first; browsers report innermost
	// first.
	x.Stacktrace.Frames = make([]frame, 0, len(report.Frames))
	for i := len(report.Frames) - 1; i >= 0; i-- {
		f := report.Frames[i]
		x.Stacktrace.Frames = append(x.Stacktrace.Frames, frame{
			Filename: "/assets/" + f.File,
			AbsPath:  r.site.Origin + "/assets/" + f.File,
			Lineno:   f.Line,
			Colno:    f.Column,
			InApp:    true,
		})
	}
	e.Exception.Values = []exception{x}

	payload, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	header, err := json.Marshal(map[string]string{"event_id": e.EventID, "sent_at": now})
	if err != nil {
		return nil, err
	}
	item, err := json.Marshal(map[string]any{"type": "event", "length": len(payload)})
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	for _, line := range [][]byte{header, item, payload} {
		out.Write(line)
		out.WriteByte('\n')
	}
	return out.Bytes(), nil
}
