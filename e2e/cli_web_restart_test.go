package e2e

// What a request sees while `flip web` restarts (docs/deployment.md, What a
// deploy guarantees to requests): a request the server accepted before
// SIGTERM is answered in full, and the server exits once it has answered.

import (
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// Ten cold Quotes from one Account hold all eight work slots and queue two
// more, and on-demand evaluation runs two at a time, so the last answers
// several seconds after SIGTERM: longer than the drain flip web used to cap
// at 5 s. Every one of them, waiting for a slot or running, is answered.
func TestWebAnswersEveryRequestInFlightAtSIGTERM(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	clock := harness.NewMutableClock(t, w, marketFixtureNow)
	proc := startQuoteCacheWeb(t, w, fw, clock, nil)
	a := loginFollowing(t, proc, recEmailA)
	waitForQuoteSnapshot(t, a, proc.BaseURL)

	cold := coldQuoteItems(t, fw)
	if len(cold) < 10 {
		t.Fatalf("only %d cold items in the fixture market, want 10", len(cold))
	}
	cold = cold[:10]
	fw.SetTimeseriesDelay(600 * time.Millisecond)
	fw.ResetTimeseriesPeak()
	// SIGTERM waits until every Quote is written on a connection of its own:
	// one still in the listener's backlog when Shutdown closes it is reset, a
	// request the server never accepted. Written means accepted: the TLS
	// handshake before the write needs the server's reply.
	quotes := &quoteWriteCounter{base: a.Transport.(*http.Transport).Clone()}
	quotes.base.DisableKeepAlives = true
	a.Transport = quotes

	replies := make(chan []quoteReply, 1)
	go func() { replies <- quoteAllAtOnce(t, a, proc.BaseURL, cold, quoteOpen) }()
	for deadline := time.Now().Add(10 * time.Second); quotes.written.Load() < int32(len(cold)) || fw.PeakTimeseriesItems() < 2; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the Quotes never reached their evaluations")
		}
	}
	signaled := time.Now()
	if err := proc.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}

	for i, reply := range <-replies {
		if reply.status != http.StatusOK {
			t.Errorf("Quote for item %d in flight at SIGTERM = %d: %s", cold[i], reply.status, reply.raw)
		}
	}
	if answered := time.Since(signaled); answered < 5*time.Second {
		t.Errorf("the last Quote answered %s after SIGTERM; the test no longer drains past the old 5 s cap", answered)
	}
	select {
	case <-proc.Exited():
	case <-time.After(10 * time.Second):
		t.Fatalf("flip web did not exit after answering its last request:\n%s", proc.Output())
	}
	if err := proc.ExitErr(); err != nil {
		t.Errorf("flip web exited with %v, want a clean exit:\n%s", err, proc.Output())
	}
}

// quoteWriteCounter counts the Quote requests it has written in full.
type quoteWriteCounter struct {
	base    *http.Transport
	written atomic.Int32
}

func (c *quoteWriteCounter) RoundTrip(req *http.Request) (*http.Response, error) {
	if !strings.Contains(req.URL.Path, "/quote/") {
		return c.base.RoundTrip(req)
	}
	trace := &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
		if info.Err == nil {
			c.written.Add(1)
		}
	}}
	return c.base.RoundTrip(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
}
