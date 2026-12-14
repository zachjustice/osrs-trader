package web

// in_flight.go bounds how many requests flip web works on at once.
//
// A request holds everything it allocated until it finishes: its goroutine
// and connection buffers, a pooled SQLite connection with its own page cache
// (allocated outside the Go heap, where GOMEMLIMIT cannot reclaim it), and a
// Recommendation's request-owned Snapshot copy. When requests arrive faster
// than one vCPU finishes them, none of that was bounded: the 2026-10-30
// production rehearsal held thousands of requests at once and reached 686 MiB
// resident plus swapped against GOMEMLIMIT=430MiB. Swapping then slowed every
// request until Caddy canceled it 30 s later (#464).
//
// So at most inFlightRequests run at once. A request arriving while all of
// them are busy waits for one in a queue of at most inFlightQueue, for at most
// inFlightWait. A request that finds the queue full, or waits too long, is
// refused 503 server_busy with Retry-After before any of its work begins: no
// session read, no token check, no journal connection. Every Plugin client
// already retries a 503 later. A waiter whose client leaves gives up its place
// and is answered nothing.
//
// The bound wraps everything below the canonical-origin check, /health and
// static files included. Recommendations use a separate preflight bound
// through authentication, replay and allowance checks, then leave it before
// waiting for a work slot. Spent Accounts can get 429 while scoring occupies
// every work slot and its queue. The preflight queue matches the work queue,
// so a burst of Recommendations waits for preflight and is answered by the
// Account's allowance rather than refused busy (#468).

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// inFlightRequests, inFlightQueue and inFlightWait are fixed review
// decisions, not configuration. One vCPU gains no throughput from running
// more requests at once; eight leaves room for requests waiting on the
// journal write lock or a commit's flush beside ones using the CPU. The queue
// absorbs a Plugin burst, and the wait is well under Caddy's 30 s
// response_header_timeout, so flip web answers a request it will not run
// rather than leaving Caddy to cancel it.
const (
	inFlightRequests                = 8
	inFlightQueue                   = 64
	inFlightWait                    = 5 * time.Second
	inFlightRetryAfter              = 5 * time.Second
	recommendationPreflightRequests = 4
	recommendationPreflightQueue    = inFlightQueue
)

// inFlightBound admits requests up to its running and queued capacities.
type inFlightBound struct {
	slots chan struct{}
	queue chan struct{}
	wait  time.Duration
}

func newInFlightBound(running, queued int, wait time.Duration) *inFlightBound {
	return &inFlightBound{
		slots: make(chan struct{}, running),
		queue: make(chan struct{}, queued),
		wait:  wait,
	}
}

// acquire takes a running slot, waiting in the queue when every slot is
// taken. It reports false without a slot when the queue is full, the wait
// expires or done closes first. A true result must be paired with release.
// entered, when not nil, is called once: as the request takes a slot at once
// or a place in the queue.
func (b *inFlightBound) acquire(done <-chan struct{}, entered func(queued bool)) bool {
	select {
	case b.slots <- struct{}{}:
		if entered != nil {
			entered(false)
		}
		return true
	default:
	}
	select {
	case b.queue <- struct{}{}:
	default:
		return false
	}
	defer func() { <-b.queue }()
	if entered != nil {
		entered(true)
	}
	timer := time.NewTimer(b.wait)
	defer timer.Stop()
	select {
	case b.slots <- struct{}{}:
		return true
	case <-timer.C:
		return false
	case <-done:
		return false
	}
}

func (b *inFlightBound) release() { <-b.slots }

// queued is how many requests are waiting for a slot.
func (b *inFlightBound) queued() int { return len(b.queue) }

// middleware runs next only for requests b admits.
func (b *inFlightBound) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		waitStart := time.Now()
		admitted := b.acquire(r.Context().Done(), func(queued bool) { recordWorkAdmission(r, queued) })
		recordWorkWait(r, time.Since(waitStart))
		if !admitted {
			if r.Context().Err() != nil {
				return
			}
			writeServerBusy(w)
			return
		}
		defer b.release()
		next.ServeHTTP(w, r)
	})
}

func writeServerBusy(w http.ResponseWriter) {
	w.Header().Set("Retry-After", strconv.Itoa(int(inFlightRetryAfter/time.Second)))
	writeErrorCode(w, http.StatusServiceUnavailable, "server_busy",
		"The server is busy. Retry after the time in Retry-After.")
}

type preflightReleaseKey struct{}

// releaseRecommendationPreflight frees an admitted request's preflight slot
// before it waits for the work lane. The middleware also releases on early
// exit.
func releaseRecommendationPreflight(r *http.Request) {
	if release, ok := r.Context().Value(preflightReleaseKey{}).(func()); ok {
		release()
	}
}

func (b *inFlightBound) middlewareExceptRecommendations(mux *http.ServeMux, next http.Handler, preflight *inFlightBound) http.Handler {
	bounded := b.middleware(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pattern := mux.Handler(r)
		if pattern == "POST /api/characters/{character_id}/recommendations" {
			waitStart := time.Now()
			admitted := preflight.acquire(r.Context().Done(), nil)
			recordPreflightWait(r, time.Since(waitStart))
			if !admitted {
				if r.Context().Err() == nil {
					writeServerBusy(w)
				}
				return
			}
			var once sync.Once
			release := func() { once.Do(preflight.release) }
			defer release()
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), preflightReleaseKey{}, release)))
			return
		}
		bounded.ServeHTTP(w, r)
	})
}
