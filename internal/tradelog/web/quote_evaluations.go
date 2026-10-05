package web

// quote_evaluations.go is issue #162's bound on on-demand Quote evaluation:
// the Market.EvaluateItem calls GET /api/quote/{item_id} makes for an item
// its tier's Market Snapshot does not hold. Every such evaluation goes
// through one quoteEvaluations per Server, which
//
//   - caches each result for the rest of its market generation, keyed by
//     (Snapshot generation, tier, item) and never by Account: an entry is
//     the global-profile ItemScore Market.EvaluateItem returned -- market
//     facts and alternatives only -- and every personal check and Portfolio
//     cap is applied by the handler afterwards, on a request-owned copy;
//   - coalesces identical concurrent misses into one evaluation
//     (singleflight), whichever Accounts asked;
//   - runs at most quoteEvaluationConcurrency evaluations at once across the
//     Server, so on-demand Quotes cannot starve the scheduler's own fetches;
//   - retains at most quoteCacheMaxEntries results per generation. A full
//     generation still answers every miss, it just retains no more: nothing
//     already cached is evicted, so no Account's requests can push out a
//     fact another Account is being served;
//   - rotates whenever a newer generation is seen -- RunMarketTick rotates
//     it after every tick, published or failed -- so nothing outlives the
//     market generation it was evaluated in. A miss still in flight across a
//     rotation completes for its own waiters but is not retained.
//
// An evaluation runs on its own goroutine under the Server's lifetime
// context, not under any one request's: a waiter that leaves (its request
// canceled) stops waiting without failing the others, and the evaluation
// itself is canceled only when its last waiter has left. close cancels every
// in-flight evaluation and waits for each to return, so shutdown never
// strands a waiter or leaks a goroutine.
//
// The per-Account allowance (limits.go's quoteLimiterConfig) is charged by
// the handler before it reaches this cache, for a cached answer as much as an
// evaluated one, so no Account's request rate depends on what other Accounts
// happen to have warmed.

import (
	"context"
	"errors"
	"sync"
)

// quoteEvaluationConcurrency is how many on-demand evaluations one Server
// runs at once; quoteCacheMaxEntries is how many results one market
// generation retains. Both are fixed review decisions, not configuration.
const (
	quoteEvaluationConcurrency = 2
	quoteCacheMaxEntries       = 256
)

// errQuoteEvaluationsClosed is every lookup's answer once the Server is
// shutting down.
var errQuoteEvaluationsClosed = errors.New("web: on-demand quote evaluation is shut down")

// quoteKey identifies one cacheable market fact. It names no Account.
type quoteKey struct {
	generation uint64
	tier       int
	itemID     int64
}

// quoteFlight is one in-progress evaluation and everything waiting on it.
// score and err are written once, before done is closed, and only read
// after it is.
type quoteFlight struct {
	done    chan struct{}
	score   *ItemScore
	err     error
	waiters int
	cancel  context.CancelFunc
}

type quoteEvaluations struct {
	evaluate func(ctx context.Context, itemID int64, tier int) (*ItemScore, error)
	slots    chan struct{}
	limit    int

	base     context.Context
	stopBase context.CancelFunc
	running  sync.WaitGroup

	mu         sync.Mutex
	closed     bool
	generation uint64
	// entries holds the current generation's finished evaluations. A nil
	// value is a cached "the market does not list this item".
	entries map[quoteKey]*ItemScore
	flights map[quoteKey]*quoteFlight
}

func newQuoteEvaluations(evaluate func(ctx context.Context, itemID int64, tier int) (*ItemScore, error), concurrency, limit int) *quoteEvaluations {
	base, stop := context.WithCancel(context.Background())
	return &quoteEvaluations{
		evaluate: evaluate,
		slots:    make(chan struct{}, concurrency),
		limit:    limit,
		base:     base,
		stopBase: stop,
		entries:  map[quoteKey]*ItemScore{},
		flights:  map[quoteKey]*quoteFlight{},
	}
}

// rotate drops every retained result when generation is newer than the one
// they were evaluated in. An older or equal generation changes nothing.
func (q *quoteEvaluations) rotate(generation uint64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.rotateLocked(generation)
}

func (q *quoteEvaluations) rotateLocked(generation uint64) {
	if generation > q.generation {
		q.generation = generation
		clear(q.entries)
	}
}

// get returns a request-owned copy of itemID's on-demand evaluation at tier
// for the Snapshot generation the caller is pricing against: the retained
// result when this generation has one, otherwise the result of the one
// evaluation every identical concurrent caller shares. (nil, nil) is an item
// the market does not list. It returns ctx's error as soon as ctx ends,
// whether or not the evaluation goes on for other waiters.
func (q *quoteEvaluations) get(ctx context.Context, generation uint64, tier int, itemID int64) (*ItemScore, error) {
	key := quoteKey{generation: generation, tier: tier, itemID: itemID}
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return nil, errQuoteEvaluationsClosed
	}
	q.rotateLocked(generation)
	if score, ok := q.entries[key]; ok {
		q.mu.Unlock()
		return score.clone(), nil
	}
	f, ok := q.flights[key]
	if !ok {
		ctx, cancel := context.WithCancel(q.base)
		f = &quoteFlight{done: make(chan struct{}), cancel: cancel}
		q.flights[key] = f
		q.running.Add(1)
		go q.run(ctx, key, f)
	}
	f.waiters++
	q.mu.Unlock()

	select {
	case <-f.done:
		return f.score.clone(), f.err
	case <-ctx.Done():
		q.mu.Lock()
		f.waiters--
		if f.waiters == 0 {
			// Nobody is left to answer: stop the work and forget the flight,
			// so a later identical miss starts afresh instead of joining a
			// canceled one.
			f.cancel()
			if q.flights[key] == f {
				delete(q.flights, key)
			}
		}
		q.mu.Unlock()
		return nil, ctx.Err()
	}
}

// run is one flight's evaluation: wait for a concurrency slot, evaluate,
// then publish the result to the flight's waiters and, when it is still the
// current generation's and there is room, to the cache.
func (q *quoteEvaluations) run(ctx context.Context, key quoteKey, f *quoteFlight) {
	defer q.running.Done()
	defer f.cancel()
	score, err := q.evaluateBounded(ctx, key)

	q.mu.Lock()
	f.score, f.err = score, err
	registered := q.flights[key] == f
	if registered {
		delete(q.flights, key)
	}
	if registered && err == nil && !q.closed && key.generation == q.generation && len(q.entries) < q.limit {
		q.entries[key] = score.clone()
	}
	q.mu.Unlock()
	close(f.done)
}

func (q *quoteEvaluations) evaluateBounded(ctx context.Context, key quoteKey) (*ItemScore, error) {
	select {
	case q.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-q.slots }()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return q.evaluate(ctx, key.itemID, key.tier)
}

// close refuses every later lookup, cancels every in-flight evaluation and
// waits until each has returned and released its waiters. Safe to call more
// than once.
func (q *quoteEvaluations) close() {
	q.mu.Lock()
	q.closed = true
	clear(q.entries)
	q.mu.Unlock()
	q.stopBase()
	q.running.Wait()
}

// retained is how many results the current generation holds.
func (q *quoteEvaluations) retained() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.entries)
}

// clone is a deep copy of s, so the cache's copy and every request's copy
// never share a slice or map. nil stays nil.
func (s *ItemScore) clone() *ItemScore {
	if s == nil {
		return nil
	}
	return &ItemScore{
		Evaluation:  s.Evaluation.Clone(),
		Measurement: s.Measurement.Clone(),
		ScoredAtMs:  s.ScoredAtMs,
	}
}
