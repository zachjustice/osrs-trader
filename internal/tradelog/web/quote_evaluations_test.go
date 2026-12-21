package web

// quote_evaluations_test.go covers that on-demand Quote evaluation is
// cached per market generation, coalesced, bounded and rate-limited. The
// first half drives quoteEvaluations directly with a gated evaluator; the
// second drives GET /api/quote/{item_id} through SecureHandler with real
// sessions, Plugin bearers and journal, as recFixture sets them up. Run
// these with -race: rotation against an in-flight miss and shutdown with
// coalesced waiters are the interleavings they exist for.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/ratelimit"
	"golang.org/x/time/rate"
)

// gatedEvaluator is an EvaluateItem stand-in that holds every evaluation
// until release is closed (or its context ends), counting calls and the
// most it ever saw running at once.
type gatedEvaluator struct {
	calls      atomic.Int64
	running    atomic.Int64
	maxRunning atomic.Int64
	entered    chan int64
	release    chan struct{}
	once       sync.Once
	// ignoreCancel makes an evaluation finish on release even after its
	// context ends, like an upstream call that cannot be interrupted.
	ignoreCancel bool
}

func newGatedEvaluator() *gatedEvaluator {
	return &gatedEvaluator{entered: make(chan int64, 1024), release: make(chan struct{})}
}

func (g *gatedEvaluator) open() { g.once.Do(func() { close(g.release) }) }

func (g *gatedEvaluator) evaluate(ctx context.Context, itemID int64, tier int) (*ItemScore, error) {
	g.calls.Add(1)
	n := g.running.Add(1)
	defer g.running.Add(-1)
	for {
		m := g.maxRunning.Load()
		if n <= m || g.maxRunning.CompareAndSwap(m, n) {
			break
		}
	}
	g.entered <- itemID
	if g.ignoreCancel {
		<-g.release
	} else {
		select {
		case <-g.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return gatedScore(itemID, tier), nil
}

// gatedScore is the one market fact an evaluation of (itemID, tier) yields.
func gatedScore(itemID int64, tier int) *ItemScore {
	return &ItemScore{Evaluation: recEvaluation(itemID, false, 2000, 300, tier), ScoredAtMs: recScoreMs + int64(tier)}
}

func (g *gatedEvaluator) awaitEntered(t *testing.T, n int) {
	t.Helper()
	for range n {
		select {
		case <-g.entered:
		case <-time.After(5 * time.Second):
			t.Fatalf("fewer than %d evaluations started", n)
		}
	}
}

func (g *gatedEvaluator) assertNoneEnters(t *testing.T) {
	t.Helper()
	select {
	case id := <-g.entered:
		t.Fatalf("evaluation of item %d started past the concurrency bound", id)
	case <-time.After(100 * time.Millisecond):
	}
}

// awaitWaiters polls until the flight for key has n waiters attached.
func awaitWaiters(t *testing.T, q *quoteEvaluations, key quoteKey, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		q.mu.Lock()
		got := 0
		if f := q.flights[key]; f != nil {
			got = f.waiters
		}
		q.mu.Unlock()
		if got == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("flight %+v has %d waiters, want %d", key, got, n)
		}
		time.Sleep(time.Millisecond)
	}
}

type quoteResult struct {
	score *ItemScore
	err   error
}

func getAsync(q *quoteEvaluations, ctx context.Context, gen uint64, tier int, item int64) chan quoteResult {
	out := make(chan quoteResult, 1)
	go func() {
		score, err := q.get(ctx, gen, tier, item)
		out <- quoteResult{score, err}
	}()
	return out
}

func receive(t *testing.T, ch chan quoteResult) quoteResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("lookup never returned")
		return quoteResult{}
	}
}

func TestQuoteEvaluationsCoalesceIdenticalMisses(t *testing.T) {
	g := newGatedEvaluator()
	q := newQuoteEvaluations(g.evaluate, quoteEvaluationConcurrency, quoteCacheMaxEntries)
	t.Cleanup(q.close)
	const waiters = 12
	results := make([]chan quoteResult, waiters)
	for i := range results {
		results[i] = getAsync(q, context.Background(), 1, 30, 561)
	}
	g.awaitEntered(t, 1)
	awaitWaiters(t, q, quoteKey{1, 30, 561}, waiters)
	g.open()
	for _, ch := range results {
		r := receive(t, ch)
		if r.err != nil || r.score == nil || r.score.Evaluation.Item.ID != 561 {
			t.Fatalf("coalesced result = %+v, %v", r.score, r.err)
		}
	}
	if got := g.calls.Load(); got != 1 {
		t.Errorf("evaluations = %d for %d identical concurrent misses, want 1", got, waiters)
	}

	// Later lookups in the generation are answered from the cache, each with
	// its own copy: mutating one reaches neither the cache nor another caller.
	first, err := q.get(context.Background(), 1, 30, 561)
	if err != nil {
		t.Fatal(err)
	}
	first.Evaluation.Best.Buy = -1
	first.Evaluation.Checks[0].Passed = false
	second, err := q.get(context.Background(), 1, 30, 561)
	if err != nil {
		t.Fatal(err)
	}
	if second.Evaluation.Best.Buy != 2000 || !second.Evaluation.Checks[0].Passed {
		t.Errorf("a caller's mutation reached the cache: %+v", second.Evaluation.Best)
	}
	if got := g.calls.Load(); got != 1 {
		t.Errorf("evaluations = %d after cache hits, want still 1", got)
	}
}

func TestQuoteEvaluationsRunAtMostTwoAtOnce(t *testing.T) {
	g := newGatedEvaluator()
	q := newQuoteEvaluations(g.evaluate, quoteEvaluationConcurrency, quoteCacheMaxEntries)
	t.Cleanup(q.close)
	var results []chan quoteResult
	for item := range int64(8) {
		results = append(results, getAsync(q, context.Background(), 1, 30, 1000+item))
	}
	g.awaitEntered(t, quoteEvaluationConcurrency)
	g.assertNoneEnters(t)
	g.open()
	for i, ch := range results {
		if r := receive(t, ch); r.err != nil || r.score.Evaluation.Item.ID != 1000+int64(i) {
			t.Errorf("item %d = %+v, %v", 1000+i, r.score, r.err)
		}
	}
	if got := g.maxRunning.Load(); got != quoteEvaluationConcurrency {
		t.Errorf("most evaluations running at once = %d, want %d", got, quoteEvaluationConcurrency)
	}
	if got := g.calls.Load(); got != 8 {
		t.Errorf("evaluations = %d, want one per distinct item", got)
	}
}

func TestQuoteEvaluationsKeyByGenerationTierAndItem(t *testing.T) {
	g := newGatedEvaluator()
	g.open()
	q := newQuoteEvaluations(g.evaluate, quoteEvaluationConcurrency, quoteCacheMaxEntries)
	t.Cleanup(q.close)
	ctx := context.Background()
	for _, tc := range []struct {
		gen   uint64
		tier  int
		item  int64
		calls int64
	}{
		{1, 30, 561, 1},
		{1, 30, 561, 1},  // cached
		{1, 120, 561, 2}, // another tier is another fact
		{1, 30, 562, 3},  // another item
		{2, 30, 561, 4},  // a newer generation rotates the cache
		{2, 120, 561, 5}, // ...dropping every older entry
		{2, 30, 561, 5},
	} {
		score, err := q.get(ctx, tc.gen, tc.tier, tc.item)
		if err != nil || score.Evaluation.Item.ID != tc.item || score.ScoredAtMs != recScoreMs+int64(tc.tier) {
			t.Fatalf("%+v = %+v, %v", tc, score, err)
		}
		if got := g.calls.Load(); got != tc.calls {
			t.Errorf("after %+v evaluations = %d, want %d", tc, got, tc.calls)
		}
	}
	if got := q.retained(); got != 2 {
		t.Errorf("retained = %d, want generation 2's two entries", got)
	}
	// A reader still holding an older generation is answered, but its result
	// is not retained: the cache holds only the current generation.
	if _, err := q.get(ctx, 1, 30, 561); err != nil {
		t.Fatal(err)
	}
	if got := g.calls.Load(); got != 6 {
		t.Errorf("evaluations = %d after an old-generation lookup, want 6", got)
	}
	if got := q.retained(); got != 2 {
		t.Errorf("retained = %d after an old-generation lookup, want 2", got)
	}
	q.rotate(3)
	if got := q.retained(); got != 0 {
		t.Errorf("retained = %d after a rotation, want 0", got)
	}
}

func TestQuoteEvaluationsRetainAtMost256PerGeneration(t *testing.T) {
	g := newGatedEvaluator()
	g.open()
	q := newQuoteEvaluations(g.evaluate, quoteEvaluationConcurrency, quoteCacheMaxEntries)
	t.Cleanup(q.close)
	ctx := context.Background()
	type entry struct {
		tier int
		item int64
	}
	var entries []entry
	for item := range int64(160) {
		for _, tier := range []int{30, 120} {
			entries = append(entries, entry{tier, 5000 + item})
		}
	}
	check := func(e entry) {
		t.Helper()
		score, err := q.get(ctx, 1, e.tier, e.item)
		if err != nil || score.Evaluation.Item.ID != e.item || score.ScoredAtMs != recScoreMs+int64(e.tier) {
			t.Fatalf("%+v = %+v, %v", e, score, err)
		}
	}
	for _, e := range entries {
		check(e)
	}
	if got := q.retained(); got != quoteCacheMaxEntries {
		t.Fatalf("retained = %d after %d distinct entries, want %d", got, len(entries), quoteCacheMaxEntries)
	}
	if got := g.calls.Load(); got != int64(len(entries)) {
		t.Fatalf("evaluations = %d, want %d", got, len(entries))
	}
	// Nothing retained was evicted to make room: the first 256 are still
	// cache hits, and every entry past the bound is still answered correctly,
	// by evaluating it again.
	for _, e := range entries[:quoteCacheMaxEntries] {
		check(e)
	}
	if got := g.calls.Load(); got != int64(len(entries)) {
		t.Errorf("evaluations = %d re-reading retained entries, want still %d", got, len(entries))
	}
	for _, e := range entries[quoteCacheMaxEntries:] {
		check(e)
	}
	if got, want := g.calls.Load(), int64(len(entries)+len(entries)-quoteCacheMaxEntries); got != want {
		t.Errorf("evaluations = %d re-reading entries past the bound, want %d", got, want)
	}
	if got := q.retained(); got != quoteCacheMaxEntries {
		t.Errorf("retained = %d, want still %d", got, quoteCacheMaxEntries)
	}
}

func TestQuoteEvaluationsRotationDuringAnInFlightMiss(t *testing.T) {
	const (
		tier     = 30
		itemID   = 561
		oldBid   = 1900
		freshBid = 2100
	)
	// Each generation's evaluation prices the item differently, so a result
	// delivered to or retained for the wrong generation shows in the bid.
	bids := [2]int{oldBid, freshBid}
	for _, tc := range []struct {
		name  string
		order [2]int // evaluation indexes, in the order they finish
	}{
		{"old generation finishes first", [2]int{0, 1}},
		{"new generation finishes first", [2]int{1, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entered := make(chan int, 3)
			releases := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
			var calls atomic.Int64
			q := newQuoteEvaluations(func(ctx context.Context, itemID int64, tier int) (*ItemScore, error) {
				call := int(calls.Add(1)) - 1
				entered <- call
				if call >= len(releases) {
					return nil, errors.New("unexpected evaluation")
				}
				select {
				case <-releases[call]:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return &ItemScore{Evaluation: recEvaluation(itemID, false, bids[call], 300, tier), ScoredAtMs: recScoreMs}, nil
			}, quoteEvaluationConcurrency, quoteCacheMaxEntries)
			t.Cleanup(q.close)
			awaitCall := func(want int) {
				t.Helper()
				select {
				case call := <-entered:
					if call != want {
						t.Fatalf("evaluation %d started, want %d", call, want)
					}
				case <-time.After(5 * time.Second):
					t.Fatalf("evaluation %d never started", want)
				}
			}
			bid := func(r quoteResult) int {
				if r.err != nil || r.score == nil || r.score.Evaluation.Best == nil {
					t.Fatalf("lookup = %+v, %v", r.score, r.err)
				}
				return r.score.Evaluation.Best.Buy
			}

			waiters := [2]chan quoteResult{getAsync(q, context.Background(), 1, tier, itemID)}
			awaitCall(0)
			q.rotate(2)
			// The newer generation's identical miss is its own evaluation,
			// not a join onto the older generation's flight.
			waiters[1] = getAsync(q, context.Background(), 2, tier, itemID)
			awaitCall(1)
			for _, call := range tc.order {
				close(releases[call])
				if got := bid(receive(t, waiters[call])); got != bids[call] {
					t.Errorf("generation %d caller bid = %d, want %d", call+1, got, bids[call])
				}
			}

			// Only the current generation's result is retained, and it is
			// the current generation's price.
			if got := q.retained(); got != 1 {
				t.Errorf("retained = %d, want 1", got)
			}
			score, err := q.get(context.Background(), 2, tier, itemID)
			if got := bid(quoteResult{score, err}); got != freshBid {
				t.Errorf("cached generation 2 bid = %d, want %d", got, freshBid)
			}
			if got := calls.Load(); got != 2 {
				t.Errorf("evaluations = %d, want the cached lookup to evaluate nothing", got)
			}
		})
	}

	// Rotating many times while lookups race against it never retains an
	// entry from a superseded generation.
	g2 := newGatedEvaluator()
	g2.open()
	q2 := newQuoteEvaluations(g2.evaluate, quoteEvaluationConcurrency, quoteCacheMaxEntries)
	t.Cleanup(q2.close)
	var wg sync.WaitGroup
	for gen := uint64(1); gen <= 50; gen++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = q2.get(context.Background(), gen, 30, int64(gen%5))
		}()
		go func() {
			defer wg.Done()
			q2.rotate(gen)
		}()
	}
	wg.Wait()
	q2.mu.Lock()
	for key := range q2.entries {
		if key.generation != q2.generation {
			t.Errorf("entry %+v retained under generation %d", key, q2.generation)
		}
	}
	q2.mu.Unlock()
}

func TestQuoteEvaluationsWaiterCancellation(t *testing.T) {
	g := newGatedEvaluator()
	q := newQuoteEvaluations(g.evaluate, quoteEvaluationConcurrency, quoteCacheMaxEntries)
	t.Cleanup(q.close)
	key := quoteKey{1, 30, 561}

	// One waiter leaving does not fail the others.
	leaving, leave := context.WithCancel(context.Background())
	gone := getAsync(q, leaving, 1, 30, 561)
	staying := getAsync(q, context.Background(), 1, 30, 561)
	g.awaitEntered(t, 1)
	awaitWaiters(t, q, key, 2)
	leave()
	if r := receive(t, gone); !errors.Is(r.err, context.Canceled) {
		t.Errorf("canceled waiter = %+v, %v, want context.Canceled", r.score, r.err)
	}
	g.assertNoneEnters(t)
	g.open()
	if r := receive(t, staying); r.err != nil || r.score == nil {
		t.Errorf("remaining waiter = %+v, %v", r.score, r.err)
	}
	if got := g.calls.Load(); got != 1 {
		t.Errorf("evaluations = %d, want 1", got)
	}

	// The last waiter leaving cancels the evaluation, and the next identical
	// miss starts a fresh one rather than joining the canceled flight.
	g2 := newGatedEvaluator()
	q2 := newQuoteEvaluations(g2.evaluate, quoteEvaluationConcurrency, quoteCacheMaxEntries)
	t.Cleanup(q2.close)
	only, cancel := context.WithCancel(context.Background())
	lone := getAsync(q2, only, 1, 30, 561)
	g2.awaitEntered(t, 1)
	cancel()
	if r := receive(t, lone); !errors.Is(r.err, context.Canceled) {
		t.Errorf("lone canceled waiter = %v", r.err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for g2.running.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the abandoned evaluation was never canceled")
		}
		time.Sleep(time.Millisecond)
	}
	if got := q2.retained(); got != 0 {
		t.Errorf("a canceled evaluation was retained: %d entries", got)
	}
	again := getAsync(q2, context.Background(), 1, 30, 561)
	g2.awaitEntered(t, 1)
	g2.open()
	if r := receive(t, again); r.err != nil || r.score == nil {
		t.Errorf("fresh miss after an abandoned one = %+v, %v", r.score, r.err)
	}
	if got := g2.calls.Load(); got != 2 {
		t.Errorf("evaluations = %d, want the abandoned one and a fresh one", got)
	}

	// A request canceled before it ever waits starts nothing.
	g3 := newGatedEvaluator()
	q3 := newQuoteEvaluations(g3.evaluate, 1, quoteCacheMaxEntries)
	t.Cleanup(q3.close)
	busy := getAsync(q3, context.Background(), 1, 30, 1) // holds the one slot
	g3.awaitEntered(t, 1)
	queued, stopQueued := context.WithCancel(context.Background())
	waiting := getAsync(q3, queued, 1, 30, 2)
	awaitWaiters(t, q3, quoteKey{1, 30, 2}, 1)
	stopQueued()
	if r := receive(t, waiting); !errors.Is(r.err, context.Canceled) {
		t.Errorf("request canceled while queued for a slot = %v", r.err)
	}
	g3.open()
	receive(t, busy)
	g3.assertNoneEnters(t)
	if got := g3.calls.Load(); got != 1 {
		t.Errorf("evaluations = %d, want the queued one never to reach the market", got)
	}
}

func TestQuoteEvaluationsAbandonedFlightDoesNotCache(t *testing.T) {
	const (
		generation = 1
		tier       = 30
		itemID     = 561
	)
	key := quoteKey{generation, tier, itemID}
	entered := make(chan int, 2)
	releases := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
	defer func() {
		for _, release := range releases {
			select {
			case <-release:
			default:
				close(release)
			}
		}
	}()
	var calls atomic.Int64
	q := newQuoteEvaluations(func(ctx context.Context, itemID int64, tier int) (*ItemScore, error) {
		call := int(calls.Add(1))
		entered <- call
		<-releases[call-1] // Deliberately ignores cancellation, as an upstream call may.
		score := gatedScore(itemID, tier)
		score.ScoredAtMs = int64(call)
		return score, nil
	}, quoteEvaluationConcurrency, quoteCacheMaxEntries)
	t.Cleanup(q.close)

	only, cancel := context.WithCancel(context.Background())
	abandoned := getAsync(q, only, generation, tier, itemID)
	if call := <-entered; call != 1 {
		t.Fatalf("first evaluation = %d, want 1", call)
	}
	q.mu.Lock()
	firstFlight := q.flights[key]
	q.mu.Unlock()
	cancel()
	if r := receive(t, abandoned); !errors.Is(r.err, context.Canceled) {
		t.Fatalf("abandoned waiter = %v, want context.Canceled", r.err)
	}

	replacement := getAsync(q, context.Background(), generation, tier, itemID)
	if call := <-entered; call != 2 {
		t.Fatalf("replacement evaluation = %d, want 2", call)
	}
	close(releases[0])
	select {
	case <-firstFlight.done:
	case <-time.After(5 * time.Second):
		t.Fatal("abandoned evaluation did not finish")
	}
	if got := q.retained(); got != 0 {
		t.Fatalf("abandoned evaluation cached %d entries while replacement was running", got)
	}
	joined := getAsync(q, context.Background(), generation, tier, itemID)
	awaitWaiters(t, q, key, 2)
	close(releases[1])
	for _, result := range []chan quoteResult{replacement, joined} {
		if r := receive(t, result); r.err != nil || r.score == nil || r.score.ScoredAtMs != 2 {
			t.Errorf("replacement waiter = %+v, %v, want evaluation 2", r.score, r.err)
		}
	}
	if score, err := q.get(context.Background(), generation, tier, itemID); err != nil || score == nil || score.ScoredAtMs != 2 {
		t.Errorf("retained evaluation = %+v, %v, want evaluation 2", score, err)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("evaluations = %d, want abandoned and replacement only", got)
	}
}

func TestQuoteEvaluationsShutdownWithInFlightCoalescedWork(t *testing.T) {
	for _, tc := range []struct {
		name         string
		ignoreCancel bool
	}{
		{"canceled", false},
		{"completed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGatedEvaluator()
			g.ignoreCancel = tc.ignoreCancel
			q := newQuoteEvaluations(g.evaluate, quoteEvaluationConcurrency, quoteCacheMaxEntries)
			const waiters = 5
			var results []chan quoteResult
			for range waiters {
				results = append(results, getAsync(q, context.Background(), 1, 30, 561))
			}
			queued := getAsync(q, context.Background(), 1, 30, 562)
			blocked := getAsync(q, context.Background(), 1, 30, 563)
			g.awaitEntered(t, 2)
			awaitWaiters(t, q, quoteKey{1, 30, 561}, waiters)

			closed := make(chan struct{})
			go func() {
				q.close()
				close(closed)
			}()
			if tc.ignoreCancel {
				// An evaluation that cannot be interrupted is waited for.
				select {
				case <-closed:
					t.Fatal("close returned while an evaluation was still running")
				case <-time.After(100 * time.Millisecond):
				}
				g.open()
			}
			select {
			case <-closed:
			case <-time.After(5 * time.Second):
				t.Fatal("close did not return")
			}
			for _, ch := range append(results, queued, blocked) {
				r := receive(t, ch)
				if tc.ignoreCancel {
					if r.err == nil && r.score == nil {
						t.Error("a completed evaluation answered nil without an error")
					}
					continue
				}
				if r.err == nil {
					t.Errorf("waiter after shutdown = %+v, want an error", r.score)
				}
			}
			if g.running.Load() != 0 {
				t.Error("an evaluation was still running after close returned")
			}
			if got := q.retained(); got != 0 {
				t.Errorf("retained = %d after close, want 0", got)
			}
			if _, err := q.get(context.Background(), 1, 30, 561); !errors.Is(err, errQuoteEvaluationsClosed) {
				t.Errorf("lookup after close = %v, want errQuoteEvaluationsClosed", err)
			}
			q.close() // idempotent
		})
	}
}

// --- through GET /api/quote/{item_id} ---

// gatedQuoteMarket is recMarket whose on-demand evaluations go through a
// gatedEvaluator, scoring any item id.
type gatedQuoteMarket struct {
	*recMarket
	gate *gatedEvaluator
}

func (m *gatedQuoteMarket) EvaluateItem(ctx context.Context, itemID int64, tier int) (*ItemScore, error) {
	return m.gate.evaluate(ctx, itemID, tier)
}

func gateQuotes(f *recFixture) *gatedEvaluator {
	g := newGatedEvaluator()
	f.s.market = &gatedQuoteMarket{recMarket: f.market, gate: g}
	return g
}

func quoteAsync(s *Server, token string, item int64, query string) chan *httptest.ResponseRecorder {
	out := make(chan *httptest.ResponseRecorder, 1)
	go func() { out <- getQuoteAsPlugin(s, token, item, query) }()
	return out
}

func receiveQuote(t *testing.T, ch chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	select {
	case rr := <-ch:
		return rr
	case <-time.After(5 * time.Second):
		t.Fatal("Quote request never returned")
		return nil
	}
}

const quoteCacheQuery = "active_offers=[]&horizon=30&gold=1000000000&slots=8"

// Eight cold Slots at once fit one Account's burst, and only two of their
// evaluations ever run together.
func TestQuoteEightColdItemsAtOnce(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	g := gateQuotes(f)
	t.Cleanup(g.open)
	token := issuePluginBearer(t, f.s, f.a, "recommendations:read")
	var results []chan *httptest.ResponseRecorder
	for i := range int64(8) {
		results = append(results, quoteAsync(f.s, token, 7000+i, quoteCacheQuery))
	}
	g.awaitEntered(t, quoteEvaluationConcurrency)
	g.assertNoneEnters(t)
	g.open()
	for i, ch := range results {
		q := decodeQuote(t, receiveQuote(t, ch))
		if q.ItemID != 7000+int64(i) || q.UserID != recOwnerA {
			t.Errorf("cold item %d = %+v", 7000+i, q)
		}
	}
	if got := g.maxRunning.Load(); got > quoteEvaluationConcurrency {
		t.Errorf("most evaluations running at once = %d, want at most %d", got, quoteEvaluationConcurrency)
	}
}

// Identical concurrent Quotes from two Accounts share one evaluation, and
// the shared market fact is personalized per caller: neither Account's
// Portfolio reaches the other's answer, or the cache.
func TestQuoteSharedEvaluationIsPersonalizedPerAccount(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	g := gateQuotes(f)
	t.Cleanup(g.open)
	slot := int64(2)
	now := time.Now().UnixMilli()
	held := offerRecord("a-open-outside", true, 1_990, 0, "BUYING", nil, recOutside, "Outside")
	held.QtyTotal, held.Slot = 100, &slot
	seedOffersFor(t, f.s, recOwnerA, held,
		offerRecord("a-sold-outside", false, 2_250, 40, "SOLD", i64(now-30_000), recOutside, "Outside"))
	tokenA := issuePluginBearer(t, f.s, f.a, "recommendations:read")
	tokenB := issuePluginBearer(t, f.s, f.b, "recommendations:read")

	liveA := strings.NewReplacer("active_offers=[]", "active_offers="+url.QueryEscape(`[{"slot":2,"item_id":106,"is_buy":true}]`),
		"slots=8", "slots=7").Replace(quoteCacheQuery)
	// Eight in all, the most the Server runs at once (in_flight.go).
	var fromA, fromB []chan *httptest.ResponseRecorder
	for range inFlightRequests / 2 {
		fromA = append(fromA, quoteAsync(f.s, tokenA, recOutside, liveA))
		fromB = append(fromB, quoteAsync(f.s, tokenB, recOutside, quoteCacheQuery))
	}
	g.awaitEntered(t, 1)
	awaitWaiters(t, f.s.quoteEvals, quoteKey{f.s.snapshots.View().Generation(), 30, recOutside}, inFlightRequests)
	g.open()

	assertA := func(q quoteResponse) {
		t.Helper()
		if q.UserID != recOwnerA || q.OpenOffers != 1 || q.RemainingSlots != 7 || q.LastSellPrice == nil ||
			*q.LastSellPrice != 2_250 || q.Qty == nil || *q.Qty != 0 || !q.LiveCapped || q.Rejected != nil {
			t.Errorf("A = %+v, want its own open Offer, sale and no rejection", q)
		}
	}
	assertB := func(q quoteResponse) {
		t.Helper()
		if q.UserID != recOwnerB || q.OpenOffers != 0 || q.RemainingSlots != 8 || q.LastSellPrice != nil ||
			q.LastBuyPrice != nil || q.Qty == nil || *q.Qty != 500 || q.Rejected != nil {
			t.Errorf("B = %+v, want an empty Portfolio, the full plan and no rejection", q)
		}
	}
	for i := range fromA {
		assertA(decodeQuote(t, receiveQuote(t, fromA[i])))
		assertB(decodeQuote(t, receiveQuote(t, fromB[i])))
	}
	// Served again from the cache, B first this time: still each its own.
	assertB(decodeQuote(t, getQuoteAsPlugin(f.s, tokenB, recOutside, quoteCacheQuery)))
	assertA(decodeQuote(t, getQuoteAsPlugin(f.s, tokenA, recOutside, liveA)))
	if got := g.calls.Load(); got != 1 {
		t.Errorf("evaluations = %d for eight concurrent and two later identical Quotes, want 1", got)
	}
	// The cached fact is the market's alone.
	f.s.quoteEvals.mu.Lock()
	for key, score := range f.s.quoteEvals.entries {
		if want := gatedScore(key.itemID, key.tier); !reflect.DeepEqual(score, want) {
			t.Errorf("cached %+v = %+v, want the unmodified market evaluation", key, score)
		}
	}
	f.s.quoteEvals.mu.Unlock()
}

// A scheduler tick rotates the cache, published or failed, and a miss in
// flight across a tick still answers its caller without being retained.
func TestQuoteCacheRotatesWithEachTick(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	g := gateQuotes(f)
	g.open()
	quote := func() {
		t.Helper()
		decodeQuote(t, getQuote(f.a, recOutside, quoteCacheQuery))
	}
	quote()
	quote()
	if got := g.calls.Load(); got != 1 {
		t.Fatalf("evaluations = %d within one generation, want 1", got)
	}
	f.tick(t)
	if got := f.s.quoteEvals.retained(); got != 0 {
		t.Errorf("retained = %d after a tick, want 0", got)
	}
	quote()
	if got := g.calls.Load(); got != 2 {
		t.Errorf("evaluations = %d after a tick, want the next request to evaluate again", got)
	}
	boom := errors.New("wiki unreachable")
	f.market.fail.Store(&boom)
	if err := runCycle(t, f.s, f.market); !errors.Is(err, boom) {
		t.Fatalf("failing tick = %v", err)
	}
	if got := f.s.quoteEvals.retained(); got != 0 {
		t.Errorf("retained = %d after a failed tick, want 0", got)
	}
}

func TestQuoteMissInFlightAcrossATick(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	g := gateQuotes(f)
	t.Cleanup(g.open)
	token := issuePluginBearer(t, f.s, f.a, "recommendations:read")
	before := f.s.snapshots.View().Generation()
	inFlight := quoteAsync(f.s, token, recOutside, quoteCacheQuery)
	g.awaitEntered(t, 1)
	ticked := make(chan struct{})
	go func() {
		defer close(ticked)
		f.tick(t)
	}()
	select {
	case <-ticked:
	case <-time.After(5 * time.Second):
		t.Fatal("a tick waited on an in-flight on-demand evaluation")
	}
	if after := f.s.snapshots.View().Generation(); after == before {
		t.Fatal("the tick published no new generation")
	}
	g.open()
	decodeQuote(t, receiveQuote(t, inFlight))
	if got := f.s.quoteEvals.retained(); got != 0 {
		t.Errorf("retained = %d, want the superseded generation's result dropped", got)
	}
	decodeQuote(t, getQuoteAsPlugin(f.s, token, recOutside, quoteCacheQuery))
	if got := g.calls.Load(); got != 2 {
		t.Errorf("evaluations = %d, want the new generation to evaluate again", got)
	}
}

// One Account's sustained Quotes are limited to its own burst; the other
// Account is still served the cached fact and keeps its own allowance, and
// Snapshot hits never spend it.
func TestQuoteRateLimitIsPerAccount(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	// Hold refill still: the handler reads the wall clock, and a slow race run
	// would otherwise earn back tokens before the requests past the burst.
	slowQuotes := quoteLimiterConfig
	slowQuotes.Rate = rate.Every(time.Hour)
	f.s.limits.quotes = ratelimit.NewRegistry(slowQuotes)
	g := gateQuotes(f)
	g.open()
	plugin := issuePluginBearer(t, f.s, f.a, "recommendations:read")
	for i := range quoteLimiterConfig.Burst {
		// Browser and Plugin sessions of one Account share its allowance, and
		// a cache hit spends it as an evaluation does.
		var rr *httptest.ResponseRecorder
		if i%2 == 0 {
			rr = getQuote(f.a, recOutside, quoteCacheQuery)
		} else {
			rr = getQuoteAsPlugin(f.s, plugin, recOutside, quoteCacheQuery)
		}
		decodeQuote(t, rr)
	}
	for _, rr := range []*httptest.ResponseRecorder{
		getQuote(f.a, recOutside, quoteCacheQuery),
		getQuoteAsPlugin(f.s, plugin, 7001, quoteCacheQuery),
	} {
		if rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") == "" {
			t.Errorf("A past its burst = %d, Retry-After %q, want 429 with retry guidance: %s",
				rr.Code, rr.Header().Get("Retry-After"), rr.Body.String())
		}
	}
	if got := g.calls.Load(); got != 1 {
		t.Errorf("evaluations = %d, want one: every other request was a cache hit or limited", got)
	}
	decodeQuote(t, getQuote(f.a, recFree, quoteCacheQuery)) // a Snapshot hit is never limited

	b := decodeQuote(t, getQuote(f.b, recOutside, quoteCacheQuery))
	if b.UserID != recOwnerB || g.calls.Load() != 1 {
		t.Errorf("B = %+v after %d evaluations, want A's cached fact served to B", b, g.calls.Load())
	}
	for i := 1; i < quoteLimiterConfig.Burst; i++ {
		decodeQuote(t, getQuote(f.b, 8000+int64(i), quoteCacheQuery))
	}
	if rr := getQuote(f.b, 8000, quoteCacheQuery); rr.Code != http.StatusTooManyRequests {
		t.Errorf("B past its own burst = %d, want 429", rr.Code)
	}
	// The limit never evicted anything: A's fact is still cached, beside the
	// evaluations of B's other nine items.
	evaluated := int64(1 + quoteLimiterConfig.Burst - 1)
	if _, err := f.s.quoteEvals.get(context.Background(), f.s.snapshots.View().Generation(), 30, recOutside); err != nil ||
		g.calls.Load() != evaluated {
		t.Errorf("cached fact after both Accounts were limited = %v with %d evaluations", err, g.calls.Load())
	}
}

// Shutting the Server down with coalesced Quotes in flight answers every
// waiting request and returns, and later Quotes that need an evaluation are
// 503 while Snapshot hits are unaffected.
func TestQuoteShutdownWithInFlightCoalescedWork(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	g := gateQuotes(f)
	t.Cleanup(g.open)
	token := issuePluginBearer(t, f.s, f.a, "recommendations:read")
	var results []chan *httptest.ResponseRecorder
	for range 4 {
		results = append(results, quoteAsync(f.s, token, recOutside, quoteCacheQuery))
	}
	g.awaitEntered(t, 1)
	awaitWaiters(t, f.s.quoteEvals, quoteKey{f.s.snapshots.View().Generation(), 30, recOutside}, 4)

	closed := make(chan struct{})
	go func() {
		f.s.quoteEvals.close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not return with coalesced work in flight")
	}
	for _, ch := range results {
		if rr := receiveQuote(t, ch); rr.Code != http.StatusServiceUnavailable {
			t.Errorf("in-flight Quote at shutdown = %d, want 503: %s", rr.Code, rr.Body.String())
		}
	}
	if g.running.Load() != 0 {
		t.Error("an evaluation outlived shutdown")
	}
	if rr := getQuoteAsPlugin(f.s, token, recOutside, quoteCacheQuery); rr.Code != http.StatusServiceUnavailable {
		t.Errorf("on-demand Quote after shutdown = %d, want 503", rr.Code)
	}
	decodeQuote(t, getQuoteAsPlugin(f.s, token, recFree, quoteCacheQuery))
}
