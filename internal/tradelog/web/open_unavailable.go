package web

import (
	"context"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"
)

// A journal that is still opening (or backing off after a failed open) is a
// temporary condition, not a server fault, but the error that says so is
// returned from deep inside whichever handler wanted the journal, and each of
// them answers its own failures with a 500. Rather than teach every handler
// about it, the open path marks the request (markJournalUnavailable) and one
// wrapper around the whole handler turns that request's 500 into a 503 with a
// Retry-After, so a client or proxy can tell "try again" from "broken".

type unavailableKey struct{}

// journalUnavailable is the per-request mark.
type journalUnavailable struct{ retryAfterSeconds atomic.Int64 } // 0 until marked

// clearJournalUnavailable withdraws the mark: the journal became available
// after all, so a later 500 on the request has some other cause.
func clearJournalUnavailable(ctx context.Context) {
	if m, ok := ctx.Value(unavailableKey{}).(*journalUnavailable); ok {
		m.retryAfterSeconds.Store(0)
	}
}

// markJournalUnavailable records that this request failed because the journal
// is not available yet. It is a no-op for a context the middleware did not
// prepare (a unit test calling a method directly).
func markJournalUnavailable(ctx context.Context, retryAfter time.Duration) {
	if m, ok := ctx.Value(unavailableKey{}).(*journalUnavailable); ok {
		m.retryAfterSeconds.Store(max(1, int64((retryAfter+time.Second-1)/time.Second)))
	}
}

// journalUnavailableMiddleware answers a 500 as 503 + Retry-After when the
// request was marked. It is idempotent: an outer wrapper's mark is the one used.
func journalUnavailableMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Context().Value(unavailableKey{}).(*journalUnavailable); ok {
			next.ServeHTTP(w, r)
			return
		}
		m := &journalUnavailable{}
		ctx := context.WithValue(r.Context(), unavailableKey{}, m)
		next.ServeHTTP(&unavailableWriter{ResponseWriter: w, mark: m}, r.WithContext(ctx))
	})
}

type unavailableWriter struct {
	http.ResponseWriter
	mark *journalUnavailable
}

func (w *unavailableWriter) WriteHeader(status int) {
	if secs := w.mark.retryAfterSeconds.Load(); status == http.StatusInternalServerError && secs > 0 {
		status = http.StatusServiceUnavailable
		w.Header().Set("Retry-After", strconv.FormatInt(secs, 10))
	}
	w.ResponseWriter.WriteHeader(status)
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *unavailableWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Flush forwards to the underlying writer when it can flush.
func (w *unavailableWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
