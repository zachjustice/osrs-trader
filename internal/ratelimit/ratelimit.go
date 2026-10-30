// Package ratelimit is the bounded, keyed token-bucket registry behind
// the login and Account-mutation limits. It wraps golang.org/x/time/rate
// rather than inventing new limiting arithmetic.
//
// A Registry holds one independent rate.Limiter per key -- a client
// address, a keyed-hash of a normalized email, an Account id -- and is
// deliberately bounded: MaxKeys caps how many distinct limiters it will ever
// hold at once, and IdleTTL expires an entry nobody has used recently, so an
// attacker who can choose an unbounded number of distinct keys (spoofed
// addresses, or a flood of unknown emails) cannot grow this process's memory
// without bound. A caller denied a limiter because the registry is full is
// treated as NOT admitted -- fail closed, never fail open -- which is also
// what keeps the cap meaningful: a flood of unique keys is starved of new
// capacity, not silently exempted from limiting altogether.
package ratelimit

import (
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// Config is one Registry's fixed shape: every limiter it creates shares the
// same rate/burst, and the registry itself shares one idle/capacity bound.
type Config struct {
	// Rate is the sustained admission rate, in events per second (construct
	// with rate.Every for a "N per minute" policy).
	Rate rate.Limit
	// Burst is the maximum events a single key may admit instantaneously.
	Burst int
	// IdleTTL is how long a key's limiter survives with no Take call before
	// Registry reclaims it.
	IdleTTL time.Duration
	// MaxKeys bounds how many distinct keys may hold a limiter at once.
	MaxKeys int
}

// Registry is safe for concurrent use.
type Registry struct {
	cfg Config

	mu       sync.Mutex
	limiters map[string]*entry
}

type entry struct {
	limiter  *rate.Limiter
	lastUsed time.Time
}

// NewRegistry builds a Registry from cfg. Every field of cfg must be
// positive; NewRegistry does not validate it, because every caller in this
// codebase constructs Config from fixed, reviewed literals (see
// internal/tradelog/web/limits.go), never from operator or request input.
func NewRegistry(cfg Config) *Registry {
	return &Registry{cfg: cfg, limiters: make(map[string]*entry)}
}

// Result is one Take call's outcome.
type Result struct {
	// Allowed reports whether the event may proceed now.
	Allowed bool
	// RetryAfter is how long the caller should wait before trying again,
	// valid only when Allowed is false. It is computed by reserving and then
	// cancelling a token (see rate.Limiter.ReserveN), never by a fixed
	// constant, so it reflects this key's actual refill schedule.
	RetryAfter time.Duration
}

// Take consumes one event for key at now, evicting idle entries first (so
// eviction runs on the same call path as admission, needing no separate
// goroutine or ticker) and refusing to grow the registry past MaxKeys for a
// key it has not already seen.
//
// now is caller-supplied, not time.Now(), so every rate-limiting decision in
// this codebase can be driven by a deterministic test clock -- see
// docs/agents' testing conventions and this package's own tests.
func (reg *Registry) Take(key string, now time.Time) Result {
	return reg.probe(key, now, true)
}

// Check reports whether Take could admit an event now without spending it.
// A later Take must decide again, since another caller can win the token.
func (reg *Registry) Check(key string, now time.Time) Result {
	return reg.probe(key, now, false)
}

func (reg *Registry) probe(key string, now time.Time, consume bool) Result {
	reg.mu.Lock()
	defer reg.mu.Unlock()

	reg.evictIdleLocked(now)

	e, ok := reg.limiters[key]
	if !ok {
		if len(reg.limiters) >= reg.cfg.MaxKeys {
			return Result{Allowed: false, RetryAfter: reg.idleTTLFloor()}
		}
		e = &entry{limiter: rate.NewLimiter(reg.cfg.Rate, reg.cfg.Burst)}
		reg.limiters[key] = e
	}
	e.lastUsed = now

	reservation := e.limiter.ReserveN(now, 1)
	if !reservation.OK() {
		// Burst is smaller than 1 event, which no configured Config in this
		// codebase does; refuse rather than admit an unaccounted event.
		return Result{Allowed: false, RetryAfter: reg.idleTTLFloor()}
	}
	if delay := reservation.DelayFrom(now); delay > 0 {
		// Give the reservation back: Take is a peek-then-decide, not a
		// guaranteed future slot, so a caller that never retries must not
		// have permanently consumed capacity another caller could have used.
		reservation.CancelAt(now)
		return Result{Allowed: false, RetryAfter: delay}
	}
	if !consume {
		reservation.CancelAt(now)
	}
	return Result{Allowed: true}
}

// idleTTLFloor is the Retry-After suggested when Take refuses admission for
// a reason other than the token bucket itself (a full registry, or an
// unreachable reservation) -- one second is a safe, small floor that still
// tells the caller to back off rather than retry immediately in a hot loop.
func (reg *Registry) idleTTLFloor() time.Duration {
	return time.Second
}

// evictIdleLocked removes every entry whose lastUsed is older than IdleTTL.
// Callers must hold reg.mu.
func (reg *Registry) evictIdleLocked(now time.Time) {
	for k, e := range reg.limiters {
		if now.Sub(e.lastUsed) > reg.cfg.IdleTTL {
			delete(reg.limiters, k)
		}
	}
}

// Len reports how many distinct keys currently hold a limiter, for test
// assertions about eviction and the capacity bound.
func (reg *Registry) Len() int {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	return len(reg.limiters)
}
