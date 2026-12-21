package e2e

// What a request sees while `flip web` restarts (docs/deployment.md, What a
// deploy guarantees to requests): a request the server accepted before
// SIGTERM is answered in full, and the server exits once it has answered.

import (
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// Ten cold Quotes from one Account hold all eight work slots and queue two
// more, and on-demand evaluation runs two at a time, so the last answers
// several seconds after SIGTERM: longer than the drain flip web used to cap
// at 5 s. Every one of them, waiting for a slot or running, is answered with
// its own item's Quote.
func TestWebAnswersEveryRequestInFlightAtSIGTERM(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	clock := harness.NewMutableClock(t, w, marketFixtureNow)
	proc := startQuoteCacheWeb(t, w, fw, clock, map[string]string{"FLIP_LOG_WORK_ADMISSIONS": "1"})
	a := loginFollowing(t, proc, recEmailA)
	// Readiness is read from /health rather than a Quote, so every Quote
	// admission in the log, however late it is read, is one of the ten.
	waitForHealth(t, a, proc.BaseURL, http.StatusOK)

	cold := coldQuoteItems(t, fw)
	if len(cold) < 10 {
		t.Fatalf("only %d cold items in the fixture market, want 10", len(cold))
	}
	cold = cold[:10]
	fw.SetTimeseriesDelay(600 * time.Millisecond)

	replies := make(chan []quoteReply, 1)
	go func() { replies <- quoteAllAtOnce(t, a, proc.BaseURL, cold, quoteOpen) }()
	// SIGTERM waits until flip web reports every Quote in a work slot or
	// queued for one. A request the server has not finished reading when
	// Shutdown begins is dropped unanswered, however completely the client
	// wrote it, so only the server can say a Quote was admitted.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		running, queued := quoteAdmissions(proc.Stderr())
		if running == 8 && queued == 2 {
			break
		}
		if running+queued > len(cold) || time.Now().After(deadline) {
			t.Fatalf("flip web admitted %d running and %d queued Quotes, want 8 and 2:\n%s", running, queued, proc.Output())
		}
	}
	signaled := time.Now()
	if err := proc.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}

	for i, reply := range <-replies {
		if q := decodeQuote(t, reply.status, reply.raw, reply.header); q.ItemID != cold[i] || q.UserID != recUserA {
			t.Errorf("Quote for item %d in flight at SIGTERM = %+v", cold[i], q)
		}
	}
	if answered := time.Since(signaled); answered <= 5*time.Second {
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

// quoteAdmissions counts the Quotes flip web's log reports taking a work slot
// at once and queueing for one (FLIP_LOG_WORK_ADMISSIONS).
func quoteAdmissions(log string) (running, queued int) {
	const quote = "flip web: work admission GET /api/characters/{character_id}/quote/{item_id} work="
	return strings.Count(log, quote+"running"), strings.Count(log, quote+"queued")
}
