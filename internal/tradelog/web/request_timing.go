package web

// request_timing.go logs where a slow request spent its time.
//
// The load rehearsal measures latency only at its client, which cannot tell
// a request that waited for one of the in-flight bound's work slots, or a
// Recommendation's preflight slot, from one that was slow to run (#491).
// So every request SecureHandler receives is timed, and one taking longer
// than slowRequestThreshold logs one line splitting its total into those
// waits and the running time they leave. The fixed threshold keeps
// production's log quiet in normal operation.
//
// The line names the route pattern, never the path, so it carries no
// Account, Character or query-string value. Its start is the arrival in
// UTC with milliseconds, which the logger's own local-time, whole-second
// prefix cannot place within a load phase.
//
// A request answered at the response deadline is logged when that answer
// is written, while its handler may still run: a wait not yet finished is
// counted as running.
//
// With Config.LogWorkAdmissions, each request also logs one
// workAdmissionPrefix line as it takes a work slot or a place in the queue
// for one. That is the only outside evidence a request was read and is
// waiting: Shutdown drops a connection whose request it has not finished
// reading, so the e2e drain test (FLIP_LOG_WORK_ADMISSIONS) signals only after
// every request it counts on has logged (#748).

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// slowRequestThreshold is the base latency budget from #490, a fixed review
// decision rather than configuration.
const slowRequestThreshold = 250 * time.Millisecond

// slowRequestPrefix starts every slow-request line; the load rehearsal
// reads the lines by it.
const slowRequestPrefix = "flip web: slow request "

// workAdmissionPrefix starts every work-admission line.
const workAdmissionPrefix = "flip web: work admission "

// requestTiming collects a request's waits. The bounds record into it from
// the handler's goroutine while the response deadline may log it from
// another, so its fields are atomic.
type requestTiming struct {
	workWait      atomic.Int64
	preflightWait atomic.Int64
	preflight     atomic.Bool
	// admitted logs the request's work admission; nil unless
	// Server.logWorkAdmissions.
	admitted func(queued bool)
}

type requestTimingKey struct{}

func timingOf(r *http.Request) *requestTiming {
	t, _ := r.Context().Value(requestTimingKey{}).(*requestTiming)
	return t
}

// recordWorkWait adds d to the request's wait for a work slot.
func recordWorkWait(r *http.Request, d time.Duration) {
	if t := timingOf(r); t != nil {
		t.workWait.Add(int64(d))
	}
}

// recordWorkAdmission logs that the request took a work slot at once or,
// when queued, a place in the queue for one.
func recordWorkAdmission(r *http.Request, queued bool) {
	if t := timingOf(r); t != nil && t.admitted != nil {
		t.admitted(queued)
	}
}

// recordPreflightWait adds d to a Recommendation's wait for a preflight
// slot.
func recordPreflightWait(r *http.Request, d time.Duration) {
	if t := timingOf(r); t != nil {
		t.preflight.Store(true)
		t.preflightWait.Add(int64(d))
	}
}

// requestTimingMiddleware logs a slowRequestPrefix line for each request
// next takes longer than slowRequestThreshold to answer.
func (s *Server) requestTimingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		timing := &requestTiming{}
		if s.logWorkAdmissions {
			timing.admitted = func(queued bool) {
				work := "running"
				if queued {
					work = "queued"
				}
				_, pattern := s.mux.Handler(r)
				s.logger.Printf("%s%s work=%s", workAdmissionPrefix, pattern, work)
			}
		}
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r.WithContext(context.WithValue(r.Context(), requestTimingKey{}, timing)))
		total := time.Since(start)
		if total <= slowRequestThreshold {
			return
		}
		status := sw.status
		if status == 0 && r.Context().Err() == nil {
			status = http.StatusOK // net/http's implicit answer
		}
		_, pattern := s.mux.Handler(r)
		s.logger.Print(slowRequestLine(pattern, status, start, total, timing))
	})
}

// slowRequestLine renders one slow request. Status 0 is a request whose
// client left before any answer.
func slowRequestLine(pattern string, status int, start time.Time, total time.Duration, t *requestTiming) string {
	if pattern == "" {
		pattern = "unmatched"
	}
	work := time.Duration(t.workWait.Load())
	preflight := time.Duration(t.preflightWait.Load())
	run := max(total-work-preflight, 0)
	var b strings.Builder
	fmt.Fprintf(&b, "%s%s status=%d start=%s total=%s", slowRequestPrefix, pattern, status,
		start.UTC().Format("2006-01-02T15:04:05.000Z07:00"), msField(total))
	if t.preflight.Load() {
		fmt.Fprintf(&b, " preflight_wait=%s", msField(preflight))
	}
	fmt.Fprintf(&b, " work_wait=%s run=%s", msField(work), msField(run))
	return b.String()
}

// msField is d in milliseconds, which time.ParseDuration reads back.
func msField(d time.Duration) string {
	return fmt.Sprintf("%.1fms", float64(d)/float64(time.Millisecond))
}

// statusWriter remembers the status of the answer written through it.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the connection's Flush.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
