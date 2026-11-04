package web

// response_deadline.go answers a request flip web has not answered in time.
//
// The in-flight bound (in_flight.go) limits how long a request waits for a
// slot, but nothing limited how long admitted work took to answer. On the
// one-vCPU host, swapping or a long journal lock wait could hold an admitted
// request past Caddy's 30 s response_header_timeout; Caddy then answered 504
// and flip web logged the cancellation (#469). So every request
// SecureHandler admits has responseDeadline, counted from its arrival, to
// begin its response. A request that has not begun by then is answered 503
// server_busy with Retry-After, like a refusal from the bound, and its
// context is canceled so the work stops at its next check.
//
// The handler keeps running until it returns, on its own goroutine, with
// its in-flight slot: the bound sits inside this one, so work the client no
// longer waits for still counts against it. Its writes after the deadline
// are discarded. A response already begun is never cut short by this
// middleware. The HTTP server's write deadline bounds the complete response.
//
// A deadline answer can follow work that committed, as Caddy's 504 could.
// Retrying a Recommendation with the same Idempotency-Key replays that
// commit.

import (
	"context"
	"log"
	"net/http"
	"runtime/debug"
	"sync"
	"time"
)

// defaultResponseDeadline is a fixed review decision, not configuration: well
// under Caddy's 30 s response_header_timeout, so a slow host still answers
// before the proxy gives up, and beyond inFlightWait plus ordinary work, so
// only a request that is stuck reaches it.
const defaultResponseDeadline = 20 * time.Second

// ResponseWriteTimeout bounds the complete response, including a body that
// continues after its first byte. net/http starts this clock when it reads the
// request; Caddy finishes buffering request bodies before proxying them.
const ResponseWriteTimeout = 45 * time.Second

// ShutdownDrain exceeds the maximum remaining write time of an accepted
// request. flip-web.service and Caddy's retry window leave further room for
// the process to exit and the replacement listener to come up.
const ShutdownDrain = ResponseWriteTimeout + 5*time.Second

// responseDeadline runs next on its own goroutine and answers server_busy
// when next has not begun its response within d.
func responseDeadline(d time.Duration, next http.Handler, logger *log.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		dw := &deadlineWriter{w: w, header: w.Header().Clone()}
		done := make(chan struct{})
		panicked := make(chan any, 1)
		go func() {
			defer close(done)
			defer func() {
				if p := recover(); p != nil {
					dw.mu.Lock()
					if dw.timedOut {
						dw.mu.Unlock()
						logger.Printf("flip web: handler panicked after response deadline: %v\n%s", p, debug.Stack())
						return
					}
					panicked <- p
					dw.mu.Unlock()
				}
			}()
			next.ServeHTTP(dw, r.WithContext(ctx))
		}()
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-done:
			dw.finish()
		case <-timer.C:
			dw.mu.Lock()
			begun := dw.begun
			if !begun {
				select {
				case p := <-panicked:
					dw.mu.Unlock()
					panic(p)
				default:
				}
				dw.timedOut = true
			}
			dw.mu.Unlock()
			if begun {
				<-done
				break
			}
			cancel()
			if r.Context().Err() == nil {
				writeServerBusy(w)
			}
			return
		}
		select {
		case p := <-panicked:
			panic(p)
		default:
		}
	})
}

// deadlineWriter holds the handler's headers apart from w until the handler
// begins its response, so a deadline answer never races the handler's own
// header writes. After a deadline answer it discards everything.
type deadlineWriter struct {
	w      http.ResponseWriter
	header http.Header

	mu       sync.Mutex
	begun    bool
	timedOut bool
}

func (dw *deadlineWriter) Header() http.Header { return dw.header }

// begin copies the handler's headers onto w. dw.mu must be held.
func (dw *deadlineWriter) begin() {
	dw.begun = true
	dst := dw.w.Header()
	clear(dst)
	for k, v := range dw.header {
		dst[k] = v
	}
}

// finish passes on the headers of a handler that returned without writing,
// as a HEAD answer can, for net/http's implicit 200.
func (dw *deadlineWriter) finish() {
	dw.mu.Lock()
	defer dw.mu.Unlock()
	if !dw.begun && !dw.timedOut {
		dw.begin()
	}
}

func (dw *deadlineWriter) WriteHeader(code int) {
	dw.mu.Lock()
	defer dw.mu.Unlock()
	if dw.timedOut || dw.begun {
		return
	}
	dw.begin()
	dw.w.WriteHeader(code)
	_ = http.NewResponseController(dw.w).Flush()
}

func (dw *deadlineWriter) Write(b []byte) (int, error) {
	dw.mu.Lock()
	defer dw.mu.Unlock()
	if dw.timedOut {
		return 0, http.ErrHandlerTimeout
	}
	first := !dw.begun
	if first {
		dw.begin()
	}
	n, err := dw.w.Write(b)
	if first {
		_ = http.NewResponseController(dw.w).Flush()
	}
	return n, err
}
