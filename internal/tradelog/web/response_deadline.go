package web

// response_deadline.go answers a request flip web has not answered in time.
//
// The in-flight bound (in_flight.go) limits how long a request waits for a
// slot, but nothing limited how long admitted work took to answer. On the
// one-vCPU host, swapping or a long journal lock wait could hold an admitted
// request past Caddy's 30 s response_header_timeout; Caddy then answered 504
// and flip web logged the cancellation (#469). So every request
// SecureHandler admits has responseDeadline, counted from its arrival, to
// complete its response. A request that has not completed by then is answered 503
// server_busy with Retry-After, like a refusal from the bound, and its
// context is canceled so the work stops at its next check.
//
// The handler keeps running until it returns, on its own goroutine, with
// its in-flight slot: the bound sits inside this one, so work the client no
// longer waits for still counts against it. Its writes after the deadline
// are discarded. Buffering keeps partial responses from reaching the socket.
// The HTTP server's write deadline leaves time to send either complete answer.
//
// A deadline answer can follow work that committed, as Caddy's 504 could.
// Retrying a Recommendation with the same Idempotency-Key replays that
// commit.

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"runtime/debug"
	"sync"
	"time"
)

// defaultResponseDeadline is a fixed review decision, not configuration: well
// under Caddy's 30 s response_header_timeout and the socket write deadline,
// leaving time to send a timeout answer. It exceeds inFlightWait plus
// ordinary work, so only a request that is stuck reaches it.
const defaultResponseDeadline = 20 * time.Second

// ResponseWriteTimeout bounds socket writes after the handler finishes or its
// deadline expires. net/http starts this clock when it reads the request;
// Caddy finishes buffering request bodies before proxying them.
const ResponseWriteTimeout = 45 * time.Second

// ShutdownDrain exceeds the maximum remaining write time of an accepted
// request. flip-web.service and Caddy's retry window leave further room for
// the process to exit and the replacement listener to come up.
const ShutdownDrain = ResponseWriteTimeout + 5*time.Second

// responseDeadline runs next on its own goroutine and answers server_busy
// when next has not completed its response within d.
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
			select {
			case p := <-panicked:
				dw.mu.Unlock()
				panic(p)
			default:
			}
			dw.timedOut = true
			dw.mu.Unlock()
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

// deadlineWriter holds the handler's headers and body until it returns, so a
// timeout never races the handler's writes or exposes a partial response.
type deadlineWriter struct {
	w      http.ResponseWriter
	header http.Header

	mu       sync.Mutex
	status   int
	body     bytes.Buffer
	timedOut bool
}

func (dw *deadlineWriter) Header() http.Header { return dw.header }

// finish commits the complete response, including headers of a handler that
// never wrote, as a HEAD answer can. The handler has returned before this call.
func (dw *deadlineWriter) finish() {
	dw.mu.Lock()
	defer dw.mu.Unlock()
	if dw.timedOut {
		return
	}
	dst := dw.w.Header()
	clear(dst)
	for k, v := range dw.header {
		dst[k] = v
	}
	if dw.status != 0 {
		dw.w.WriteHeader(dw.status)
	}
	if dw.body.Len() != 0 {
		_, _ = dw.body.WriteTo(dw.w)
	}
}

func (dw *deadlineWriter) WriteHeader(code int) {
	dw.mu.Lock()
	defer dw.mu.Unlock()
	if dw.timedOut || dw.status != 0 {
		return
	}
	dw.status = code
}

func (dw *deadlineWriter) Write(b []byte) (int, error) {
	dw.mu.Lock()
	defer dw.mu.Unlock()
	if dw.timedOut {
		return 0, http.ErrHandlerTimeout
	}
	if dw.status == 0 {
		dw.status = http.StatusOK
	}
	return dw.body.Write(b)
}

// Flush is deferred with the rest of the response until the handler returns.
func (dw *deadlineWriter) Flush() {}
